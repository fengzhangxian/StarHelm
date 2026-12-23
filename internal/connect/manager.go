package connect

import (
	"bufio"
	"context"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	randv2 "math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/hashicorp/yamux"
	qrcode "github.com/skip2/go-qrcode"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/relay"
	"starhelm/internal/store"
)

const (
	MaxConcurrentMobileDevices = 5
	MaxConcurrentDesktopPeers  = 8
	PeerRoleMobile             = "mobile"
	PeerRoleDesktopPeer        = "desktop_peer"
	SessionTTL                 = time.Hour
	PairSlotTTL                = 3 * time.Minute
	IdempotencyTTL             = 5 * time.Minute
	MaxIdempotencyEntries      = 1024
	MaxIdempotencyRespBytes    = 256 * 1024
	EventRingCapacity          = 500
	TerminalCoalesceInterval   = 100 * time.Millisecond
)

func normalizePeerRole(role string) string {
	if strings.EqualFold(strings.TrimSpace(role), PeerRoleDesktopPeer) {
		return PeerRoleDesktopPeer
	}
	return PeerRoleMobile
}

// ScreenProvider fetches the latest authoritative live terminal screen for a task.
type ScreenProvider func(ctx context.Context, taskID string) (string, uint64)

// Options wires desktop dependencies into the StarHelm Connect Manager.
type Options struct {
	Store           *store.Store
	RPCFn           RPCDispatcher
	SnapFn          SnapshotProvider
	BootstrapMetaFn BootstrapMetaProvider
	ScreenFn        ScreenProvider
	EmitFn          func(event string, payload any)
	NowFunc         func() time.Time
	SyncCoord       domain.SyncCoordinator
}

type activePairSlot struct {
	pairCode     string
	pairCodeHash string
	xPriv        *ecdh.PrivateKey
	expiresAt    time.Time
	requireCode6 bool
}

type pendingPairState struct {
	approval  domain.PendingPairApproval
	devicePub string
	accountID string
	decision  chan bool
}

type mobileSession struct {
	sessionID    string
	token        string
	deviceID     string
	devicePubKey string
	role         string // "mobile" | "desktop_peer"
	purpose      string // "" (shared/rpc) | "ws" (dedicated desktop peer live stream)
	spaceID      string
	c2sKey       []byte
	s2cKey       []byte
	rxAEAD       cipher.AEAD
	txAEAD       cipher.AEAD
	bindReqNonce bool
	expiresAt    time.Time

	mu                  sync.Mutex
	lastC2S             uint64
	nextS2C             uint64
	wsCancel            context.CancelFunc
	wsSendCh            chan connectproto.MobileWSEvent
	connected           bool
	wsUsed              bool
	wsDone              chan struct{}
	watchedTaskID       string
	needFullScreen      bool
	peerScreenSeq       uint64
	peerScreenMainHash  string
	peerScreenTruncated bool
}

type idempotencyEntry struct {
	resp      connectproto.MobileRPCResponse
	createdAt time.Time
	seq       uint64
	expiresAt time.Time
}

type bufferedEvent struct {
	seq   uint64
	event connectproto.MobileWSEvent
}

// Manager runs the desktop-side StarHelm Connect Remote Bridge, E2EE session manager,
// pure-Go outbound yamux tunnel client, event coalescer, and offline push dispatcher.
type Manager struct {
	store           *store.Store
	rpcFn           RPCDispatcher
	snapFn          SnapshotProvider
	bootstrapMetaFn BootstrapMetaProvider
	screenFn        ScreenProvider
	emitFn          func(event string, payload any)
	nowFn   func() time.Time
	replay  *connectproto.ReplayGuard
	webhook *relay.PushDispatcher

	fcmMu        sync.Mutex
	fcmKey       string
	fcmDisp      *relay.PushDispatcher
	pushDedupMu  sync.Mutex
	recentPushAt map[string]time.Time

	peerAlertMu       sync.Mutex
	recentRelayAlerts map[string]time.Time
	recentRelayPushes map[string]time.Time
	lastPushPullAt    time.Time

	mu                  sync.RWMutex
	running             bool
	peerRelayOnly       bool
	runCtx              context.Context
	runCancel           context.CancelFunc
	hostID           string
	hostName         string
	hostPub          ed25519.PublicKey
	hostPriv         ed25519.PrivateKey
	lanListener      net.Listener
	lanHTTPServer    *http.Server
	boundPort           int
	lanURL              string
	tsURL               string
	cachedLocalRoutes   []connectproto.RouteCandidate
	cachedRoutesPort    int
	cachedRoutesLAN     bool
	cachedRoutesTS      bool
	cachedRoutesValid   bool
	relayURL         string
	allowRelay       bool
	relayEndpointURL string
	relayConnected   bool
	relayError       string
	relayCtrlMu      sync.Mutex
	relayCtrlEnc     *json.Encoder
	relaySession     *yamux.Session

	pairSlot    *activePairSlot
	pendingPair *pendingPairState

	sessions    map[string]*mobileSession // sessionID -> session
	idemp       map[string]idempotencyEntry
	idempSeq    uint64

	evMu            sync.Mutex
	evSeq           uint64
	evRing          []bufferedEvent
	termPending     map[string]any // taskId -> latest screen payload coalesced every 100ms
	termWakeCh      chan struct{}
	termFlushActive atomic.Bool

	holidaysCacheMu sync.RWMutex
	holidaysRawKV   string
	holidaysParsed  map[string]string

	pushSem chan struct{}

	syncCoord            domain.SyncCoordinator
	OnMobileDevicePaired func(ctx context.Context, dev domain.PairedMobileDevice)
	onRelayStateChanged  func(connected bool)
	onRemoteWatchChanged func(taskIDs []string)
	peerClientMu         sync.Mutex
	peerClient           *PeerClient
	peerScreenMu         sync.Mutex
	peerScreen           *peerScreenWatcher
	flushTaskBlobsFn     func(ctx context.Context, taskID string)

	wakeTunnelCh chan struct{}
	closed       atomic.Bool

	loadSettingsFn          func(ctx context.Context) (domain.AppSettings, error)
	runTunnelSessionFn      func(ctx context.Context, relayBaseURL string) error
	tunnelBackoffInitial    time.Duration
	tunnelBarrierTimeout    time.Duration
	tunnelHeartbeatInterval time.Duration
	tunnelPongTimeout       time.Duration
	networkWatchInterval    time.Duration
	wsReplayHandoffHook     func()

	widgetPushMu       sync.Mutex
	widgetPushTimer    *time.Timer
	widgetPushLastSent time.Time
	widgetPushPending  bool
	widgetPushReason   string
	widgetDebounce     time.Duration
	widgetMinGap       time.Duration
}

func NewManager(opts Options) *Manager {
	nowFn := opts.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	wh, _ := relay.NewPushDispatcher(relay.PushConfig{})
	return &Manager{
		store:           opts.Store,
		rpcFn:           opts.RPCFn,
		snapFn:          opts.SnapFn,
		bootstrapMetaFn: opts.BootstrapMetaFn,
		screenFn:        opts.ScreenFn,
		emitFn:          opts.EmitFn,
		nowFn:        nowFn,
		replay:       connectproto.NewReplayGuard(connectproto.MaxClockSkewMs),
		webhook:      wh,
		sessions:     make(map[string]*mobileSession),
		idemp:        make(map[string]idempotencyEntry),
		evRing:         make([]bufferedEvent, 0, EventRingCapacity),
		termPending:    make(map[string]any),
		termWakeCh:     make(chan struct{}, 1),
		pushSem:        make(chan struct{}, 16),
		syncCoord:      opts.SyncCoord,
		wakeTunnelCh:   make(chan struct{}, 1),
		widgetDebounce: 2 * time.Second,
		widgetMinGap:   5 * time.Second,
	}
}

// SetSyncCoordinator wires the distributed sync engine into Connect for mutual trust,
// LAN hot-op ingestion, unified space metadata, and single-source push enforcement.
func (m *Manager) SetSyncCoordinator(coord domain.SyncCoordinator) {
	m.mu.Lock()
	m.syncCoord = coord
	m.mu.Unlock()
}

// SetBootstrapMetaProvider registers an optional lightweight metadata provider so
// mobile.bootstrap and mobile.listTasks avoid invoking full Snapshot() hydration.
func (m *Manager) SetBootstrapMetaProvider(fn BootstrapMetaProvider) {
	m.mu.Lock()
	m.bootstrapMetaFn = fn
	m.mu.Unlock()
}

// SetOnMobileDevicePaired registers an optional callback invoked whenever /pair approves
// a mobile device so the host can automatically register it as a mobile_client in group.json.
func (m *Manager) SetOnMobileDevicePaired(fn func(ctx context.Context, dev domain.PairedMobileDevice)) {
	m.mu.Lock()
	m.OnMobileDevicePaired = fn
	m.mu.Unlock()
}

// SetFlushTaskBlobsFn registers an optional synchronous callback invoked during peer.handoffPrepare
// to flush the task's latest terminal screen and steps blobs before handing off to another host.
func (m *Manager) SetFlushTaskBlobsFn(fn func(ctx context.Context, taskID string)) {
	m.mu.Lock()
	m.flushTaskBlobsFn = fn
	m.mu.Unlock()
}

// SetOnRelayStateChanged registers an optional callback invoked whenever the outbound
// Relay tunnel transitions between connected and disconnected (false -> true or true -> false).
func (m *Manager) SetOnRelayStateChanged(fn func(connected bool)) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.onRelayStateChanged = fn
	m.mu.Unlock()
}

func shouldRunPeerRelayOnly(cc domain.ConnectConfig, sc domain.SyncConfig) (bool, string) {
	if cc.Enabled {
		return false, ""
	}
	if sc.Enabled && strings.EqualFold(strings.TrimSpace(sc.MailboxKind), domain.SyncMailboxRelay) {
		relayURL := strings.TrimRight(strings.TrimSpace(sc.RelayURL), "/")
		if relayURL != "" {
			return true, relayURL
		}
	}
	return false, ""
}

// LocalRouteCandidates returns this host's active LAN, Tailscale, and Relay route candidates.
func (m *Manager) LocalRouteCandidates() []connectproto.RouteCandidate {
	m.mu.RLock()
	running := m.running
	peerOnly := m.peerRelayOnly
	relayConnected := m.relayConnected
	port := m.boundPort
	lanURL := strings.TrimSpace(m.lanURL)
	tsURL := strings.TrimSpace(m.tsURL)
	relayURL := strings.TrimSpace(m.relayURL)
	relayEndpoint := strings.TrimSpace(m.relayEndpointURL)
	hostID := strings.TrimSpace(m.hostID)
	m.mu.RUnlock()

	if !running || (peerOnly && !relayConnected) {
		return nil
	}

	allowLAN := !peerOnly
	allowTailscale := !peerOnly
	allowRelay := true
	if m.store != nil {
		if cfg, err := m.store.LoadSettings(context.Background()); err == nil {
			cc := cfg.EffectiveConnectConfig()
			sc := cfg.EffectiveSyncConfig()
			if !peerOnly {
				allowLAN = cc.AllowLAN
				allowTailscale = cc.AllowTailscale
				allowRelay = cc.AllowRelay
			}
			if relayURL == "" {
				if strings.TrimSpace(sc.RelayURL) != "" {
					relayURL = strings.TrimSpace(sc.RelayURL)
				} else if strings.TrimSpace(cc.RelayURL) != "" {
					relayURL = strings.TrimSpace(cc.RelayURL)
				}
			}
		}
	}

	out := make([]connectproto.RouteCandidate, 0, 4)
	seen := make(map[string]bool, 4)
	add := func(cand connectproto.RouteCandidate) {
		clean := strings.TrimRight(strings.TrimSpace(cand.BaseURL), "/")
		if clean == "" || seen[clean] {
			return
		}
		seen[clean] = true
		cand.BaseURL = clean
		out = append(out, cand)
	}

	if port > 0 {
		m.mu.RLock()
		cacheHit := m.cachedRoutesValid && m.cachedRoutesPort == port && m.cachedRoutesLAN == allowLAN && m.cachedRoutesTS == allowTailscale
		var discovered []connectproto.RouteCandidate
		if cacheHit {
			discovered = append([]connectproto.RouteCandidate(nil), m.cachedLocalRoutes...)
		}
		m.mu.RUnlock()
		if !cacheHit {
			discovered, _, _ = DiscoverLocalRoutes(port, allowLAN, allowTailscale)
			m.mu.Lock()
			if m.boundPort == port {
				m.cachedLocalRoutes = append([]connectproto.RouteCandidate(nil), discovered...)
				m.cachedRoutesPort = port
				m.cachedRoutesLAN = allowLAN
				m.cachedRoutesTS = allowTailscale
				m.cachedRoutesValid = true
			}
			m.mu.Unlock()
		}
		for _, rt := range discovered {
			add(rt)
		}
	}
	if allowLAN && lanURL != "" {
		add(connectproto.RouteCandidate{
			Kind:     connectproto.RouteLAN,
			BaseURL:  lanURL,
			Priority: 1,
		})
	}
	if allowTailscale && tsURL != "" {
		add(connectproto.RouteCandidate{
			Kind:     connectproto.RouteTailscale,
			BaseURL:  tsURL,
			Priority: 2,
		})
	}
	if allowRelay {
		ep := relayEndpoint
		if ep == "" && relayURL != "" && hostID != "" {
			ep = strings.TrimRight(relayURL, "/") + "/h/" + hostID
		}
		if ep != "" {
			add(connectproto.RouteCandidate{
				Kind:     connectproto.RouteRelay,
				BaseURL:  ep,
				Priority: 3,
			})
		}
	}
	return out
}

// LocalRouteURLs returns the ordered BaseURL strings of this host's active local & relay routes.
func (m *Manager) LocalRouteURLs() []string {
	cands := m.LocalRouteCandidates()
	if len(cands) == 0 {
		return nil
	}
	urls := make([]string, 0, len(cands))
	for _, c := range cands {
		if strings.TrimSpace(c.BaseURL) != "" {
			urls = append(urls, c.BaseURL)
		}
	}
	return urls
}

func (m *Manager) getSyncCoordinator() domain.SyncCoordinator {
	m.mu.RLock()
	coord := m.syncCoord
	m.mu.RUnlock()
	return coord
}

// LocalBridgeURL returns the loopback HTTP URL of the active local Connect bridge (empty if not listening).
func (m *Manager) LocalBridgeURL() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if !m.running || m.boundPort <= 0 {
		return ""
	}
	return fmt.Sprintf("http://127.0.0.1:%d", m.boundPort)
}

// HostIdentity returns a copy of this desktop's self-certifying Connect Ed25519 identity.
func (m *Manager) HostIdentity() (hostID string, pub ed25519.PublicKey, priv ed25519.PrivateKey) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.hostPub) > 0 {
		pub = append(ed25519.PublicKey(nil), m.hostPub...)
	}
	if len(m.hostPriv) > 0 {
		priv = append(ed25519.PrivateKey(nil), m.hostPriv...)
	}
	return m.hostID, pub, priv
}

func (m *Manager) nowMs() int64 {
	return m.nowFn().UnixMilli()
}

// RunLoop initializes Connect if enabled in settings and keeps it synced with settings changes.
// When disabled (the default), it opens ZERO ports and makes ZERO outbound connections.
// Terminal coalescing uses an on-demand timer armed only while terminal frames are pending (0 idle wakeups).
func (m *Manager) RunLoop(ctx context.Context) {
	m.applyFromSettings(ctx)
	var termTimer *time.Timer
	var timerC <-chan time.Time
	defer func() {
		if termTimer != nil {
			termTimer.Stop()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			m.Close()
			return
		case <-m.termWakeCh:
			if timerC == nil {
				if termTimer == nil {
					termTimer = time.NewTimer(TerminalCoalesceInterval)
				} else {
					termTimer.Reset(TerminalCoalesceInterval)
				}
				timerC = termTimer.C
			}
		case <-timerC:
			timerC = nil
			if m.termFlushActive.CompareAndSwap(false, true) {
				go func() {
					defer m.termFlushActive.Store(false)
					m.flushCoalescedTerminalEvents()
					// Re-arm if new terminal frames arrived while flushing.
					m.evMu.Lock()
					hasMore := len(m.termPending) > 0
					m.evMu.Unlock()
					if hasMore && !m.closed.Load() {
						select {
						case m.termWakeCh <- struct{}{}:
						default:
						}
					}
				}()
			}
		}
	}
}

// OnSettingsChanged starts, stops, or reconfigures Connect immediately when desktop settings change.
func (m *Manager) OnSettingsChanged(ctx context.Context) {
	m.applyFromSettings(ctx)
}

// SetOnRemoteWatchChanged registers a callback invoked whenever remote desktop peers
// start, switch, or stop watching live terminal streams on this host.
func (m *Manager) SetOnRemoteWatchChanged(fn func(taskIDs []string)) {
	m.mu.Lock()
	m.onRemoteWatchChanged = fn
	m.mu.Unlock()
}

func (m *Manager) notifyRemoteWatchChanged() {
	m.mu.RLock()
	cb := m.onRemoteWatchChanged
	if cb == nil {
		m.mu.RUnlock()
		return
	}
	seen := make(map[string]bool)
	var ids []string
	for _, s := range m.sessions {
		s.mu.Lock()
		active := s.connected
		tid := s.watchedTaskID
		s.mu.Unlock()
		if active && tid != "" && !seen[tid] {
			seen[tid] = true
			ids = append(ids, tid)
		}
	}
	m.mu.RUnlock()
	cb(ids)
}

// Close shuts down local listener, outbound relay tunnel, and all active mobile WebSockets cleanly.
func (m *Manager) Close() {
	if m.closed.Swap(true) {
		return
	}
	m.StopRemoteTaskScreenWatch()
	m.stopServices()
}

func (m *Manager) applyFromSettings(ctx context.Context) {
	if m.closed.Load() || m.store == nil {
		return
	}
	cfg, err := m.store.LoadSettings(ctx)
	if err != nil {
		return
	}
	cc := cfg.EffectiveConnectConfig()
	sc := cfg.EffectiveSyncConfig()
	peerOnly, peerRelayURL := shouldRunPeerRelayOnly(cc, sc)
	if peerOnly {
		meta, _ := m.store.GetSyncSpaceMeta(ctx)
		if meta == nil || strings.TrimSpace(meta.SpaceID) == "" {
			peerOnly = false
			peerRelayURL = ""
		}
	}
	if !cc.Enabled && !peerOnly {
		m.stopServices()
		m.reloadIdentityIfChanged(ctx, cc)
		m.emitChanged()
		return
	}
	if err := m.ensureIdentity(ctx, cc); err != nil {
		return
	}

	effectiveRelayURL := cc.RelayURL
	effectiveAllowRelay := cc.AllowRelay
	if peerOnly {
		effectiveRelayURL = peerRelayURL
		effectiveAllowRelay = true
	}

	m.mu.Lock()
	alreadyRunning := m.running
	prevPeerOnly := m.peerRelayOnly
	prevRelay := m.relayURL
	prevAllowRelay := m.allowRelay
	prevPort := m.boundPort
	m.relayURL = effectiveRelayURL
	m.allowRelay = effectiveAllowRelay
	if prevRelay != effectiveRelayURL || !effectiveAllowRelay {
		m.relayEndpointURL = ""
	}
	if cc.HostName != "" {
		m.hostName = cc.HostName
	}
	m.mu.Unlock()

	modeChanged := alreadyRunning && prevPeerOnly != peerOnly
	portChanged := !peerOnly && cc.PreferredPort != 0 && prevPort != 0 && prevPort != cc.PreferredPort
	if !alreadyRunning || modeChanged || portChanged {
		m.stopServices()
		m.startServices(cc, peerOnly, effectiveRelayURL)
	} else if prevRelay != effectiveRelayURL || prevAllowRelay != effectiveAllowRelay {
		m.triggerTunnelReconnect()
	} else if !peerOnly {
		m.refreshLocalRoutesAndSync(cc)
	} else {
		m.syncStateToRelay(ctx)
	}
	m.emitChanged()
}

func (m *Manager) reloadIdentityIfChanged(ctx context.Context, cc domain.ConnectConfig) {
	m.mu.RLock()
	curHostID := m.hostID
	m.mu.RUnlock()
	if curHostID == "" || m.store == nil {
		return
	}
	ident, err := m.store.GetConnectHostIdentity(ctx)
	if err != nil || ident == nil {
		return
	}
	pB, err1 := connectproto.DecodeB64(ident.PubKeyB64)
	kB, err2 := connectproto.DecodeB64(ident.PrivKeyB64)
	if err1 != nil || err2 != nil || len(pB) != ed25519.PublicKeySize || len(kB) != ed25519.PrivateKeySize {
		return
	}
	pub := ed25519.PublicKey(pB)
	priv := ed25519.PrivateKey(kB)
	newHostID := connectproto.DeriveHostID(pub)
	if newHostID == "" || newHostID == curHostID {
		return
	}
	m.mu.Lock()
	m.hostID = newHostID
	m.hostPub = pub
	m.hostPriv = priv
	if hn := strings.TrimSpace(cc.HostName); hn != "" {
		m.hostName = hn
	}
	m.mu.Unlock()
}

func (m *Manager) ensureIdentity(ctx context.Context, cc domain.ConnectConfig) error {
	m.mu.RLock()
	curHostID := m.hostID
	hasID := curHostID != "" && len(m.hostPriv) == ed25519.PrivateKeySize
	m.mu.RUnlock()

	ident, err := m.store.GetConnectHostIdentity(ctx)
	if err != nil {
		return err
	}
	var pub ed25519.PublicKey
	var priv ed25519.PrivateKey
	var hostID string
	if ident != nil {
		pB, err1 := connectproto.DecodeB64(ident.PubKeyB64)
		kB, err2 := connectproto.DecodeB64(ident.PrivKeyB64)
		if err1 == nil && err2 == nil && len(pB) == ed25519.PublicKeySize && len(kB) == ed25519.PrivateKeySize {
			pub = ed25519.PublicKey(pB)
			priv = ed25519.PrivateKey(kB)
			hostID = connectproto.DeriveHostID(pub)
		}
	}
	if hasID {
		if hostID == "" || hostID == curHostID {
			return nil
		}
		// Stored identity changed (e.g. ResolveMachineClone("new_host")):
		// stop existing listeners/relay tunnel & peer client before loading the new identity.
		m.stopServices()
	}
	if len(priv) != ed25519.PrivateKeySize {
		pub, priv, err = connectproto.GenerateEd25519Keypair()
		if err != nil {
			return err
		}
		hostID = connectproto.DeriveHostID(pub)
		_ = m.store.SaveConnectHostIdentity(ctx, domain.ConnectHostIdentity{
			HostID:     hostID,
			PubKeyB64:  connectproto.EncodeB64(pub),
			PrivKeyB64: connectproto.EncodeB64(priv),
			CreatedAt:  m.nowFn().UTC(),
		})
	}
	hostName := strings.TrimSpace(cc.HostName)
	if hostName == "" {
		if hn, err := os.Hostname(); err == nil && strings.TrimSpace(hn) != "" {
			hostName = strings.TrimSpace(hn)
		} else {
			hostName = "StarHelm 电脑"
		}
	}
	m.mu.Lock()
	m.hostID = hostID
	m.hostPub = pub
	m.hostPriv = priv
	m.hostName = hostName
	m.mu.Unlock()
	return nil
}

func (m *Manager) startServices(cc domain.ConnectConfig, peerRelayOnly bool, relayURL string) {
	runCtx, runCancel := context.WithCancel(context.Background())

	var ln net.Listener
	var err error
	var boundPort int
	var httpSrv *http.Server
	var discoveredRoutes []connectproto.RouteCandidate
	var lanURL, tsURL string

	if !peerRelayOnly {
		if cc.AllowLAN || cc.AllowTailscale {
			port := cc.PreferredPort
			if port < 1024 || port > 65535 {
				port = domain.DefaultConnectPort
			}
			ln, err = net.Listen("tcp4", fmt.Sprintf("0.0.0.0:%d", port))
			if err != nil {
				ln, err = net.Listen("tcp4", "0.0.0.0:0")
			}
		}
		if ln != nil {
			if ta, ok := ln.Addr().(*net.TCPAddr); ok {
				boundPort = ta.Port
			}
			httpSrv = &http.Server{
				Handler:           m.bridgeHandler(),
				ReadHeaderTimeout: 10 * time.Second,
				IdleTimeout:       120 * time.Second,
			}
			go func() {
				_ = httpSrv.Serve(ln)
			}()
		}
		discoveredRoutes, lanURL, tsURL = DiscoverLocalRoutes(boundPort, cc.AllowLAN, cc.AllowTailscale)
	}

	effectiveRelayURL := strings.TrimRight(strings.TrimSpace(relayURL), "/")
	if effectiveRelayURL == "" {
		effectiveRelayURL = cc.RelayURL
	}
	allowRelay := cc.AllowRelay
	if peerRelayOnly {
		allowRelay = true
	}

	m.mu.Lock()
	m.running = true
	m.peerRelayOnly = peerRelayOnly
	m.runCtx = runCtx
	m.runCancel = runCancel
	m.lanListener = ln
	m.lanHTTPServer = httpSrv
	m.boundPort = boundPort
	m.lanURL = lanURL
	m.tsURL = tsURL
	m.cachedLocalRoutes = append([]connectproto.RouteCandidate(nil), discoveredRoutes...)
	m.cachedRoutesPort = boundPort
	m.cachedRoutesLAN = !peerRelayOnly && cc.AllowLAN
	m.cachedRoutesTS = !peerRelayOnly && cc.AllowTailscale
	m.cachedRoutesValid = true
	m.relayURL = effectiveRelayURL
	m.allowRelay = allowRelay
	m.relayConnected = false
	m.relayError = ""
	m.mu.Unlock()

	go m.watchNetworkAndRunTunnel(runCtx)
}

func (m *Manager) stopServices() {
	m.mu.Lock()
	cancel := m.runCancel
	httpSrv := m.lanHTTPServer
	ln := m.lanListener
	ySess := m.relaySession
	wasRelayConnected := m.relayConnected
	onRelayChanged := m.onRelayStateChanged
	sessions := make([]*mobileSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.running = false
	m.peerRelayOnly = false
	m.runCancel = nil
	m.lanHTTPServer = nil
	m.lanListener = nil
	m.boundPort = 0
	m.lanURL = ""
	m.tsURL = ""
	m.cachedLocalRoutes = nil
	m.cachedRoutesValid = false
	m.relaySession = nil
	m.relayURL = ""
	m.allowRelay = false
	m.relayConnected = false
	m.relayError = ""
	m.relayEndpointURL = ""
	m.sessions = make(map[string]*mobileSession)
	m.pairSlot = nil
	m.mu.Unlock()

	m.widgetPushMu.Lock()
	if m.widgetPushTimer != nil {
		m.widgetPushTimer.Stop()
		m.widgetPushTimer = nil
	}
	m.widgetPushPending = false
	m.widgetPushMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if httpSrv != nil {
		shCtx, shCancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = httpSrv.Shutdown(shCtx)
		shCancel()
	}
	if ln != nil {
		_ = ln.Close()
	}
	if ySess != nil {
		_ = ySess.Close()
	}
	for _, s := range sessions {
		s.mu.Lock()
		wsCancel := s.wsCancel
		s.mu.Unlock()
		if wsCancel != nil {
			wsCancel()
		}
	}
	m.peerClientMu.Lock()
	pc := m.peerClient
	m.peerClient = nil
	m.peerClientMu.Unlock()
	if pc != nil {
		pc.Close()
	}
	if wasRelayConnected && onRelayChanged != nil && !m.closed.Load() {
		go onRelayChanged(false)
	}
}

// WakeTunnel signals the outbound relay tunnel loop to re-read settings immediately.
func (m *Manager) WakeTunnel() {
	if m == nil {
		return
	}
	select {
	case m.wakeTunnelCh <- struct{}{}:
	default:
	}
}

func (m *Manager) triggerTunnelReconnect() {
	m.mu.RLock()
	ySess := m.relaySession
	m.mu.RUnlock()
	if ySess != nil {
		_ = ySess.Close()
	}
	m.WakeTunnel()
}

// IsEnabled reports whether StarHelm Connect (full mobile + peer mode) is currently running.
func (m *Manager) IsEnabled() bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.running && !m.peerRelayOnly
}

// PeerTunnelReachable reports whether same-space desktop peers can reach this host over
// StarHelm Connect — either because full Connect is running, or because the automatic
// peer-only Relay tunnel is running and currently connected to the Relay.
func (m *Manager) PeerTunnelReachable() bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return (m.running && !m.peerRelayOnly) || (m.running && m.peerRelayOnly && m.relayConnected)
}

// Status returns the live desktop Connect status for Settings UI & Snapshot.
func (m *Manager) Status(ctx context.Context) *domain.ConnectStatus {
	cfg, _ := m.store.LoadSettings(ctx)
	cc := cfg.EffectiveConnectConfig()
	devices, _ := m.store.ListPairedMobileDevices(ctx)

	m.mu.RLock()
	onlineByPub := map[string]bool{}
	onlineCount := 0
	for _, s := range m.sessions {
		s.mu.Lock()
		c := s.connected
		s.mu.Unlock()
		if c {
			onlineByPub[s.devicePubKey] = true
			if normalizePeerRole(s.role) == PeerRoleMobile {
				onlineCount++
			}
		}
	}
	st := &domain.ConnectStatus{
		Enabled:            cc.Enabled,
		HostID:             m.hostID,
		HostName:           m.hostName,
		LANURL:             m.lanURL,
		LANReachable:       m.lanURL != "" && m.running && !m.peerRelayOnly,
		TailscaleURL:       m.tsURL,
		TailscaleReachable: m.tsURL != "" && m.running && !m.peerRelayOnly,
		RelayURL:           cc.RelayURL,
		RelayEndpointURL:   m.relayEndpointURL,
		RelayConnected:     m.relayConnected,
		RelayError:         m.relayError,
		OnlineDevices:      onlineCount,
		PairedDevices:      make([]domain.PairedMobileDevice, 0, len(devices)),
	}
	if m.pendingPair != nil && m.nowFn().Before(m.pendingPair.approval.ExpiresAt) {
		ap := m.pendingPair.approval
		st.PendingApproval = &ap
	}
	m.mu.RUnlock()

	for _, d := range devices {
		d.Online = onlineByPub[d.DevicePubKey]
		st.PairedDevices = append(st.PairedDevices, d)
	}
	return st
}

// StartPairingSession mints a fresh 3-minute single-use QR pairing payload and syncs its SHA-256 hash to Relay.
func (m *Manager) StartPairingSession(ctx context.Context) (*domain.ConnectPairingSession, error) {
	cfg, err := m.store.LoadSettings(ctx)
	if err != nil {
		return nil, err
	}
	cc := cfg.EffectiveConnectConfig()
	if !cc.Enabled {
		return nil, errors.New("请先开启「移动连接」开关")
	}
	if err := m.ensureIdentity(ctx, cc); err != nil {
		return nil, err
	}
	m.mu.RLock()
	running := m.running
	peerOnly := m.peerRelayOnly
	m.mu.RUnlock()
	if !running || peerOnly {
		m.stopServices()
		m.startServices(cc, false, cc.RelayURL)
	}

	pairCode, err := connectproto.RandomToken(18)
	if err != nil {
		return nil, err
	}
	xPriv, err := connectproto.GenerateX25519Keypair()
	if err != nil {
		return nil, err
	}
	exp := m.nowFn().UTC().Add(PairSlotTTL)
	slot := &activePairSlot{
		pairCode:     pairCode,
		pairCodeHash: connectproto.PairCodeHash(pairCode),
		xPriv:        xPriv,
		expiresAt:    exp,
		requireCode6: cc.RequireConfirmCode,
	}

	m.mu.Lock()
	m.pairSlot = slot
	m.pendingPair = nil
	hostID := m.hostID
	hostName := m.hostName
	hostPub := m.hostPub
	port := m.boundPort
	relayEndpoint := m.relayEndpointURL
	relayURL := cc.RelayURL
	m.mu.Unlock()

	rawRoutes, _, _ := DiscoverLocalRoutes(port, cc.AllowLAN, cc.AllowTailscale)
	// Keep QR payload compact (best 1 LAN + best 1 Tailscale + Relay) so QR version stays low & easy for phone cameras to scan.
	routes := make([]connectproto.RouteCandidate, 0, 3)
	hasLAN, hasTS := false, false
	for _, rt := range rawRoutes {
		if rt.Kind == connectproto.RouteLAN && !hasLAN {
			routes = append(routes, rt)
			hasLAN = true
		} else if rt.Kind == connectproto.RouteTailscale && !hasTS {
			routes = append(routes, rt)
			hasTS = true
		}
	}
	if cc.AllowRelay && relayURL != "" {
		ep := relayEndpoint
		if ep == "" {
			ep = strings.TrimRight(relayURL, "/") + "/h/" + hostID
		}
		routes = append(routes, connectproto.RouteCandidate{
			Kind:     connectproto.RouteRelay,
			BaseURL:  ep,
			Priority: 3,
		})
	}

	qrPayload := connectproto.QRPairingPayload{
		V:             connectproto.ProtocolVersion,
		HostID:        hostID,
		HostName:      hostName,
		HostPubKey:    connectproto.EncodeB64(hostPub),
		PairX25519Pub: connectproto.EncodeB64(xPriv.PublicKey().Bytes()),
		PairCode:      pairCode,
		RelayURL:      relayURL,
		Routes:        routes,
		ExpiresAtMs:   exp.UnixMilli(),
		RequireCode6:  cc.RequireConfirmCode,
	}
	rawJSON, _ := json.Marshal(qrPayload)
	pairURI := "starhelm://pair?v=1&d=" + connectproto.EncodeB64(rawJSON)

	pngBytes, err := qrcode.Encode(pairURI, qrcode.Low, 640)
	if err != nil {
		return nil, fmt.Errorf("生成配对二维码失败: %w", err)
	}
	qrDataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)

	// Push pairCodeHash (NEVER plaintext pairCode!) to Relay so 5G/isolated-Wi-Fi first pairing works!
	m.syncStateToRelay(ctx)
	m.emitChanged()

	return &domain.ConnectPairingSession{
		PairURI:      pairURI,
		QRDataURL:    qrDataURL,
		HostID:       hostID,
		ExpiresAt:    exp,
		RequireCode6: cc.RequireConfirmCode,
	}, nil
}

// ApprovePendingPair approves or rejects an in-flight 6-digit visual confirmation pairing request.
func (m *Manager) ApprovePendingPair(ctx context.Context, approvalID string, approve bool) error {
	m.mu.Lock()
	pp := m.pendingPair
	if pp == nil || (approvalID != "" && pp.approval.ID != approvalID) {
		m.mu.Unlock()
		return errors.New("没有待确认的配对请求或已过期")
	}
	m.pendingPair = nil
	m.mu.Unlock()

	select {
	case pp.decision <- approve:
	default:
	}
	m.emitChanged()
	return nil
}

// RevokeDevice removes a paired phone, immediately drops its active session/WS, and updates the Relay edge allowlist.
func (m *Manager) RevokeDevice(ctx context.Context, idOrPubKey string) error {
	devices, _ := m.store.ListPairedMobileDevices(ctx)
	var targetPub string
	for _, d := range devices {
		if d.ID == idOrPubKey || d.DevicePubKey == idOrPubKey {
			targetPub = d.DevicePubKey
			break
		}
	}
	deleted, err := m.store.DeletePairedMobileDevice(ctx, idOrPubKey)
	if err != nil {
		return err
	}
	if !deleted {
		return errors.New("未找到该已授权设备")
	}

	// Disconnect active sessions for that device immediately (<1s revocation guarantee!)
	idList := []string{idOrPubKey}
	var pubList []string
	if targetPub != "" {
		pubList = append(pubList, targetPub)
	}
	pubList = append(pubList, idOrPubKey)
	m.dropSessionsForPeers(idList, pubList)

	m.syncStateToRelay(ctx)
	m.emitChanged()
	return nil
}

func (m *Manager) dropSessionsForPeers(deviceIDs, devicePubKeys []string) {
	idSet := make(map[string]bool, len(deviceIDs))
	for _, id := range deviceIDs {
		if s := strings.TrimSpace(id); s != "" {
			idSet[s] = true
		}
	}
	pubSet := make(map[string]bool, len(devicePubKeys))
	for _, pk := range devicePubKeys {
		if s := strings.TrimSpace(pk); s != "" {
			pubSet[s] = true
		}
	}

	m.mu.Lock()
	var toDrop []*mobileSession
	for sid, sess := range m.sessions {
		if idSet[sess.deviceID] || pubSet[sess.devicePubKey] {
			toDrop = append(toDrop, sess)
			delete(m.sessions, sid)
		}
	}
	m.mu.Unlock()

	for _, sess := range toDrop {
		sess.mu.Lock()
		ch := sess.wsSendCh
		cancel := sess.wsCancel
		sess.mu.Unlock()
		if ch != nil {
			select {
			case ch <- connectproto.MobileWSEvent{Type: "revoked", TsMs: m.nowMs()}:
				if cancel != nil {
					time.AfterFunc(250*time.Millisecond, cancel)
				}
			default:
				if cancel != nil {
					cancel()
				}
			}
		} else if cancel != nil {
			cancel()
		}
	}
}

// SyncSpaceMembers automatically authorizes all other desktop_admin members (as desktop_peer)
// and mobile_client members (as mobile) in the signed Sync Space group, and immediately revokes
// any previously space-synced desktop_peer or mobile member in the same space that is no longer
// present in group.Members. Locally paired mobile devices without a SpaceID are untouched.
func (m *Manager) SyncSpaceMembers(ctx context.Context, group domain.SyncSpaceGroup) {
	if m.store == nil {
		return
	}
	spaceID := strings.TrimSpace(group.SpaceID)
	if spaceID == "" {
		return
	}

	m.mu.RLock()
	selfHostID := strings.TrimSpace(m.hostID)
	var selfPubB64 string
	if len(m.hostPub) == ed25519.PublicKeySize {
		selfPubB64 = connectproto.EncodeB64(m.hostPub)
	}
	coord := m.syncCoord
	m.mu.RUnlock()

	if selfHostID == "" && coord != nil {
		selfHostID = strings.TrimSpace(coord.SelfHostID())
	}
	if selfHostID == "" || selfPubB64 == "" {
		if ident, err := m.store.GetConnectHostIdentity(ctx); err == nil && ident != nil {
			if selfHostID == "" {
				selfHostID = strings.TrimSpace(ident.HostID)
			}
			if selfPubB64 == "" {
				selfPubB64 = strings.TrimSpace(ident.PubKeyB64)
			}
		}
	}

	now := m.nowFn().UTC()
	activeDesktopPubs := make(map[string]bool, len(group.Members))
	activeMobilePubs := make(map[string]bool, len(group.Members))
	for _, mem := range group.Members {
		role := strings.TrimSpace(mem.Role)
		isDesktop := strings.EqualFold(role, domain.SyncRoleDesktopAdmin)
		isMobile := strings.EqualFold(role, domain.SyncRoleMobileClient)
		if !isDesktop && !isMobile {
			continue
		}
		pubB64 := strings.TrimSpace(mem.PubKey)
		if pubB64 == "" {
			continue
		}
		memHostID := strings.TrimSpace(mem.HostID)
		if (selfHostID != "" && strings.EqualFold(memHostID, selfHostID)) || (selfPubB64 != "" && pubB64 == selfPubB64) {
			continue
		}

		var fp string
		if pubBytes, err := connectproto.DecodeB64(pubB64); err == nil && len(pubBytes) > 0 {
			fp = connectproto.PubKeyFingerprint(ed25519.PublicKey(pubBytes))
		}
		existing, _ := m.store.GetPairedMobileDeviceByPubKey(ctx, pubB64)
		accID := strings.TrimSpace(mem.AccountID)
		if accID == "" {
			accID = strings.TrimSpace(group.AccountID)
		}

		if isDesktop {
			activeDesktopPubs[pubB64] = true
			peerID := "peer_" + memHostID
			if memHostID == "" {
				peerID = "peer_" + uuid.NewString()[:8]
			}
			pairedAt := mem.AddedAt
			if existing != nil {
				if strings.TrimSpace(existing.ID) != "" {
					peerID = existing.ID
				}
				if !existing.PairedAt.IsZero() {
					pairedAt = existing.PairedAt
				}
			}
			if pairedAt.IsZero() {
				pairedAt = now
			}
			peer := domain.PairedMobileDevice{
				ID:               peerID,
				DevicePubKey:     pubB64,
				Fingerprint:      fp,
				Name:             fallbackName(mem.HostName, fallbackName(memHostID, "StarHelm 桌面")),
				Platform:         "desktop",
				Role:             PeerRoleDesktopPeer,
				SpaceID:          spaceID,
				HostID:           memHostID,
				AccountID:        accID,
				NotifyCheckpoint: false,
				NotifyDone:       false,
				NotifyCodeReview: false,
				PairedAt:         pairedAt,
			}
			if existing != nil {
				peer.LastSeenAt = existing.LastSeenAt
			}
			_ = m.store.UpsertPairedPeer(ctx, peer)
			continue
		}

		// SyncRoleMobileClient -> authorize as PeerRoleMobile in paired_mobile_devices for cross-host access!
		activeMobilePubs[pubB64] = true
		mobID := ""
		if existing != nil && strings.TrimSpace(existing.ID) != "" {
			mobID = existing.ID
		} else if memHostID != "" {
			if strings.HasPrefix(memHostID, "mob_") {
				mobID = memHostID
			} else {
				mobID = "mob_" + memHostID
			}
		} else {
			mobID = "mob_" + uuid.NewString()[:8]
		}
		pairedAt := mem.AddedAt
		platform := "mobile"
		existingName := ""
		if existing != nil {
			if !existing.PairedAt.IsZero() {
				pairedAt = existing.PairedAt
			}
			if strings.TrimSpace(existing.Platform) != "" {
				platform = existing.Platform
			}
			existingName = existing.Name
		}
		if pairedAt.IsZero() {
			pairedAt = now
		}
		mob := domain.PairedMobileDevice{
			ID:               mobID,
			DevicePubKey:     pubB64,
			Fingerprint:      fp,
			Name:             fallbackName(mem.HostName, fallbackName(existingName, fallbackName(memHostID, "StarHelm 手机"))),
			Platform:         platform,
			Role:             PeerRoleMobile,
			SpaceID:          spaceID,
			HostID:           memHostID,
			AccountID:        accID,
			NotifyCheckpoint: true,
			NotifyDone:       true,
			NotifyCodeReview: true,
			PairedAt:         pairedAt,
		}
		if existing != nil {
			mob.PushToken = existing.PushToken
			mob.PushChannel = existing.PushChannel
			mob.NotifyCheckpoint = existing.NotifyCheckpoint
			mob.NotifyDone = existing.NotifyDone
			mob.NotifyCodeReview = existing.NotifyCodeReview
			mob.DNDStart = existing.DNDStart
			mob.DNDEnd = existing.DNDEnd
			mob.LastSeenAt = existing.LastSeenAt
		}
		_ = m.store.UpsertPairedPeer(ctx, mob)
	}

	var revokedIDs []string
	var revokedPubs []string
	var revokedHostIDs []string

	if existingPeers, err := m.store.ListPairedPeersByRole(ctx, PeerRoleDesktopPeer); err == nil {
		for _, p := range existingPeers {
			if strings.TrimSpace(p.SpaceID) != spaceID {
				continue
			}
			pub := strings.TrimSpace(p.DevicePubKey)
			if !activeDesktopPubs[pub] {
				if _, delErr := m.store.DeletePairedMobileDevice(ctx, pub); delErr == nil {
					revokedIDs = append(revokedIDs, p.ID)
					revokedPubs = append(revokedPubs, pub)
					if strings.TrimSpace(p.HostID) != "" {
						revokedHostIDs = append(revokedHostIDs, strings.TrimSpace(p.HostID))
					}
				}
			}
		}
	}
	if existingMobiles, err := m.store.ListPairedPeersByRole(ctx, PeerRoleMobile); err == nil {
		for _, p := range existingMobiles {
			if strings.TrimSpace(p.SpaceID) != spaceID {
				continue
			}
			pub := strings.TrimSpace(p.DevicePubKey)
			if !activeMobilePubs[pub] {
				if _, delErr := m.store.DeletePairedMobileDevice(ctx, pub); delErr == nil {
					revokedIDs = append(revokedIDs, p.ID)
					revokedPubs = append(revokedPubs, pub)
				}
			}
		}
	}
	if len(revokedPubs) > 0 {
		m.dropSessionsForPeers(revokedIDs, revokedPubs)
		if len(revokedHostIDs) > 0 {
			m.peerClientMu.Lock()
			pc := m.peerClient
			m.peerClientMu.Unlock()
			if pc != nil {
				for _, hid := range revokedHostIDs {
					pc.InvalidateSession(hid)
				}
			}
		}
	}

	m.syncStateToRelay(ctx)
	m.emitChanged()
	if len(activeMobilePubs) > 0 {
		go m.PullMissingMobilePushFromPeers(context.Background())
	}
}

// --- Outbound Pure-Go Tunnel Client (WSS + yamux + 15s Heartbeat + Sleep/Wake + Interface Watcher) ---

const (
	connectNetworkWatchInterval = 15 * time.Second
	connectSleepWakeGap         = 35 * time.Second
)

func (m *Manager) loadSettings(ctx context.Context) (domain.AppSettings, error) {
	if m.loadSettingsFn != nil {
		return m.loadSettingsFn(ctx)
	}
	return m.store.LoadSettings(ctx)
}

func jitterBackoff(d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	// Apply +/-25% uniform jitter to prevent synchronized reconnect storms.
	factor := 0.75 + randv2.Float64()*0.5
	jittered := time.Duration(float64(d) * factor)
	if jittered <= 0 {
		return time.Millisecond
	}
	return jittered
}

func (m *Manager) watchNetworkAndRunTunnel(ctx context.Context) {
	loopCtx, loopCancel := context.WithCancel(ctx)
	watchDone := make(chan struct{})
	defer func() {
		loopCancel()
		<-watchDone
	}()

	watchInterval := m.networkWatchInterval
	if watchInterval <= 0 {
		watchInterval = connectNetworkWatchInterval
	}

	// Monitor OS network interface changes (VPN connect/disconnect, Wi-Fi switches) & laptop sleep/wake
	go func() {
		defer close(watchDone)
		lastFP := InterfaceFingerprint()
		lastTick := time.Now()
		tk := time.NewTicker(watchInterval)
		defer tk.Stop()
		for {
			select {
			case <-loopCtx.Done():
				return
			case now := <-tk.C:
				wallGap := now.Sub(lastTick)
				lastTick = now
				fp := InterfaceFingerprint()
				if wallGap > connectSleepWakeGap || (fp != "" && fp != lastFP) {
					lastFP = fp
					if cfg, err := m.loadSettings(loopCtx); err == nil {
						m.refreshLocalRoutesAndSync(cfg.EffectiveConnectConfig())
					}
					m.triggerTunnelReconnect()
				}
			}
		}
	}()

	initialBackoff := m.tunnelBackoffInitial
	if initialBackoff <= 0 {
		initialBackoff = time.Second
	}
	const maxBackoff = 15 * time.Second
	backoff := initialBackoff

	waitBackoff := func() bool {
		wait := jitterBackoff(backoff)
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-loopCtx.Done():
			return false
		case <-m.wakeTunnelCh:
			backoff = initialBackoff
			return true
		case <-timer.C:
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
			return true
		}
	}

	for {
		if loopCtx.Err() != nil {
			return
		}
		cfg, err := m.loadSettings(loopCtx)
		if err != nil {
			if loopCtx.Err() != nil {
				return
			}
			m.setRelayStatus(false, "", err.Error())
			if !waitBackoff() {
				return
			}
			continue
		}
		cc := cfg.EffectiveConnectConfig()
		sc := cfg.EffectiveSyncConfig()
		peerOnly, peerRelayURL := shouldRunPeerRelayOnly(cc, sc)
		var targetRelayURL string
		if cc.Enabled {
			if cc.AllowRelay {
				targetRelayURL = strings.TrimRight(strings.TrimSpace(cc.RelayURL), "/")
			}
		} else if peerOnly {
			targetRelayURL = peerRelayURL
		}
		if targetRelayURL == "" {
			m.setRelayStatus(false, "", "")
			select {
			case <-loopCtx.Done():
				return
			case <-m.wakeTunnelCh:
			}
			continue
		}

		start := time.Now()
		if m.runTunnelSessionFn != nil {
			err = m.runTunnelSessionFn(loopCtx, targetRelayURL)
		} else {
			err = m.runSingleTunnelSession(loopCtx, targetRelayURL)
		}
		if loopCtx.Err() != nil {
			return
		}
		if time.Since(start) > 20*time.Second {
			backoff = initialBackoff
		}
		errMsg := ""
		if err != nil {
			errMsg = err.Error()
		}
		m.setRelayStatus(false, "", errMsg)

		if !waitBackoff() {
			return
		}
	}
}

func (m *Manager) runSingleTunnelSession(ctx context.Context, relayBaseURL string) error {
	wsURL := strings.TrimRight(strings.TrimSpace(relayBaseURL), "/") + "/v1/host/connect"
	wsURL = strings.Replace(wsURL, "https://", "wss://", 1)
	wsURL = strings.Replace(wsURL, "http://", "ws://", 1)

	dialCtx, dialCancel := context.WithTimeout(ctx, 12*time.Second)
	wsConn, httpResp, err := websocket.Dial(dialCtx, wsURL, nil)
	dialCancel()
	if err != nil {
		if httpResp != nil && httpResp.Body != nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(httpResp.Body, 4096))
			_ = httpResp.Body.Close()
		}
		return fmt.Errorf("连接中继失败: %w", err)
	}
	wsConn.SetReadLimit(connectproto.MaxHTTPBodyBytes)

	// 1) Self-certifying Ed25519 challenge-response
	hsCtx, hsCancel := context.WithTimeout(ctx, 12*time.Second)
	_, chRaw, err := wsConn.Read(hsCtx)
	if err != nil {
		hsCancel()
		_ = wsConn.CloseNow()
		return err
	}
	var ch connectproto.HostChallengePayload
	if err := json.Unmarshal(chRaw, &ch); err != nil {
		hsCancel()
		_ = wsConn.CloseNow()
		return err
	}
	m.mu.RLock()
	hostPub := m.hostPub
	hostPriv := m.hostPriv
	hostName := m.hostName
	m.mu.RUnlock()

	tsMs := m.nowMs()
	if ch.ServerTimeMs > 0 && abs64(tsMs-ch.ServerTimeMs) > 30_000 {
		tsMs = ch.ServerTimeMs
	}
	sig := ed25519.Sign(hostPriv, connectproto.HostChallengeMessage(ch.Challenge, tsMs))
	authBytes, _ := json.Marshal(connectproto.HostAuthPayload{
		HostPubKeyB64: connectproto.EncodeB64(hostPub),
		HostName:      hostName,
		TsMs:          tsMs,
		SignatureB64:  connectproto.EncodeB64(sig),
	})
	if err := wsConn.Write(hsCtx, websocket.MessageText, authBytes); err != nil {
		hsCancel()
		_ = wsConn.CloseNow()
		return err
	}
	_, resRaw, err := wsConn.Read(hsCtx)
	hsCancel()
	if err != nil {
		_ = wsConn.CloseNow()
		return err
	}
	var authRes connectproto.HostAuthResult
	if err := json.Unmarshal(resRaw, &authRes); err != nil || !authRes.OK {
		_ = wsConn.CloseNow()
		return fmt.Errorf("中继鉴权失败: %s", authRes.Error)
	}

	// 2) Upgrade to yamux.Client bound to a per-session context so stale goroutines exit on reconnect.
	sessCtx, sessCancel := context.WithCancel(ctx)
	defer sessCancel()

	netConn := websocket.NetConn(sessCtx, wsConn, websocket.MessageBinary)
	yCfg := yamux.DefaultConfig()
	yCfg.EnableKeepAlive = true
	yCfg.KeepAliveInterval = 15 * time.Second
	yCfg.ConnectionWriteTimeout = 10 * time.Second
	yCfg.LogOutput = io.Discard
	ySess, err := yamux.Client(netConn, yCfg)
	if err != nil {
		_ = netConn.Close()
		return err
	}
	defer ySess.Close()

	// 3) Open control stream #1 to push routes, authorized pubkeys, pairCodeHash, and 15s app heartbeats
	ctrlStream, err := ySess.OpenStream()
	if err != nil {
		return err
	}
	defer ctrlStream.Close()

	ctrlEnc := json.NewEncoder(ctrlStream)
	sendSessionControl := func(msg connectproto.ControlMessage) error {
		m.relayCtrlMu.Lock()
		if sessCtx.Err() != nil || m.relayCtrlEnc != ctrlEnc {
			m.relayCtrlMu.Unlock()
			return errors.New("relay session closed")
		}
		err := ctrlEnc.Encode(msg)
		m.relayCtrlMu.Unlock()
		return err
	}

	m.mu.Lock()
	m.relaySession = ySess
	m.mu.Unlock()
	m.relayCtrlMu.Lock()
	m.relayCtrlEnc = ctrlEnc
	m.relayCtrlMu.Unlock()
	defer func() {
		sessCancel()
		m.relayCtrlMu.Lock()
		if m.relayCtrlEnc == ctrlEnc {
			m.relayCtrlEnc = nil
		}
		m.relayCtrlMu.Unlock()
		m.mu.Lock()
		if m.relaySession == ySess {
			m.relaySession = nil
		}
		m.mu.Unlock()
	}()

	// 4) Run 15s application-level ping/pong heartbeat on control stream (5s timeout, 2 consecutive misses -> tear down)
	pongCh := make(chan struct{}, 4)
	go func() {
		defer sessCancel()
		sc := bufio.NewScanner(ctrlStream)
		for sc.Scan() {
			var cm connectproto.ControlMessage
			if json.Unmarshal(sc.Bytes(), &cm) == nil && cm.Type == "pong" {
				select {
				case pongCh <- struct{}{}:
				default:
				}
			}
		}
		_ = ySess.Close()
	}()

	// Push initial allowlist & routes and wait for an ordered ping/pong barrier on the same control stream
	// so Relay is guaranteed to have applied authorizedPubs before we advertise RelayConnected = true.
	m.syncStateToRelay(sessCtx)
	barrierTimeout := m.tunnelBarrierTimeout
	if barrierTimeout <= 0 {
		barrierTimeout = 5 * time.Second
	}
	drainPongCh(pongCh)
	if err := sendSessionControl(connectproto.ControlMessage{Type: "ping"}); err != nil {
		_ = ySess.Close()
		return fmt.Errorf("relay initial sync barrier ping failed: %w", err)
	}
	barrierTimer := time.NewTimer(barrierTimeout)
	select {
	case <-pongCh:
		barrierTimer.Stop()
	case <-barrierTimer.C:
		_ = ySess.Close()
		return fmt.Errorf("relay initial sync barrier timed out after %s", barrierTimeout)
	case <-sessCtx.Done():
		barrierTimer.Stop()
		_ = ySess.Close()
		return sessCtx.Err()
	}
	m.setRelayStatus(true, authRes.RelayBaseURL, "")

	heartbeatInterval := m.tunnelHeartbeatInterval
	if heartbeatInterval <= 0 {
		heartbeatInterval = 15 * time.Second
	}
	pongTimeout := m.tunnelPongTimeout
	if pongTimeout <= 0 {
		pongTimeout = 5 * time.Second
	}
	go func() {
		tk := time.NewTicker(heartbeatInterval)
		defer tk.Stop()
		misses := 0
		lastBeat := time.Now()
		sleepGap := heartbeatInterval + 10*time.Second
		for {
			select {
			case <-sessCtx.Done():
				_ = ySess.Close()
				return
			case now := <-tk.C:
				if now.Sub(lastBeat) > sleepGap {
					// Laptop woke from sleep — immediately reset stale socket!
					_ = ySess.Close()
					return
				}
				lastBeat = now
				drainPongCh(pongCh)
				if err := sendSessionControl(connectproto.ControlMessage{Type: "ping"}); err != nil {
					_ = ySess.Close()
					return
				}
				pongTimer := time.NewTimer(pongTimeout)
				select {
				case <-pongCh:
					pongTimer.Stop()
					misses = 0
				case <-pongTimer.C:
					misses++
					if misses >= 2 {
						_ = ySess.Close()
						return
					}
				case <-sessCtx.Done():
					pongTimer.Stop()
					_ = ySess.Close()
					return
				}
			}
		}
	}()

	// 5) Serve incoming Relay yamux streams directly on the exact same Remote Bridge HTTP/WS handler!
	srv := &http.Server{
		Handler:           m.bridgeHandler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	defer srv.Close()
	err = srv.Serve(&yamuxListener{session: ySess})
	return err
}

func drainPongCh(ch <-chan struct{}) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

type yamuxListener struct {
	session *yamux.Session
}

func (l *yamuxListener) Accept() (net.Conn, error) { return l.session.AcceptStream() }
func (l *yamuxListener) Close() error              { return l.session.Close() }
func (l *yamuxListener) Addr() net.Addr            { return l.session.LocalAddr() }

func (m *Manager) sendRelayControl(msg connectproto.ControlMessage) error {
	m.relayCtrlMu.Lock()
	enc := m.relayCtrlEnc
	if enc == nil {
		m.relayCtrlMu.Unlock()
		return errors.New("relay control stream not ready")
	}
	err := enc.Encode(msg)
	m.relayCtrlMu.Unlock()
	return err
}

func (m *Manager) syncStateToRelay(ctx context.Context) {
	cfg, err := m.store.LoadSettings(ctx)
	if err != nil {
		return
	}
	cc := cfg.EffectiveConnectConfig()
	devices, _ := m.store.ListPairedMobileDevices(ctx)

	m.mu.RLock()
	peerOnly := m.peerRelayOnly
	port := m.boundPort
	hostName := m.hostName
	var pairHash string
	var pairExp int64
	if !peerOnly && m.pairSlot != nil && m.nowFn().Before(m.pairSlot.expiresAt) {
		pairHash = m.pairSlot.pairCodeHash
		pairExp = m.pairSlot.expiresAt.UnixMilli()
	}
	m.mu.RUnlock()

	authPubs := make([]string, 0, len(devices))
	for _, d := range devices {
		if peerOnly && normalizePeerRole(d.Role) != PeerRoleDesktopPeer {
			continue
		}
		if strings.TrimSpace(d.DevicePubKey) != "" {
			authPubs = append(authPubs, strings.TrimSpace(d.DevicePubKey))
		}
	}

	var routes []connectproto.RouteCandidate
	var lanURL, tsURL string
	if !peerOnly {
		routes, lanURL, tsURL = DiscoverLocalRoutes(port, cc.AllowLAN, cc.AllowTailscale)
	}
	m.mu.Lock()
	m.lanURL = lanURL
	m.tsURL = tsURL
	m.cachedLocalRoutes = append([]connectproto.RouteCandidate(nil), routes...)
	m.cachedRoutesPort = port
	m.cachedRoutesLAN = !peerOnly && cc.AllowLAN
	m.cachedRoutesTS = !peerOnly && cc.AllowTailscale
	m.cachedRoutesValid = true
	m.mu.Unlock()

	data, _ := json.Marshal(connectproto.HostSyncState{
		HostName:             hostName,
		Routes:               routes,
		AuthorizedDevicePubs: authPubs,
		PairCodeHash:         pairHash,
		PairExpiresAtMs:      pairExp,
	})
	_ = m.sendRelayControl(connectproto.ControlMessage{
		Type: "sync_state",
		Data: data,
	})
}

func (m *Manager) refreshLocalRoutesAndSync(cc domain.ConnectConfig) {
	m.syncStateToRelay(context.Background())
}

func (m *Manager) setRelayStatus(connected bool, endpointURL, errMsg string) {
	m.mu.Lock()
	prevConnected := m.relayConnected
	changed := prevConnected != connected || m.relayError != errMsg || (endpointURL != "" && m.relayEndpointURL != endpointURL)
	m.relayConnected = connected
	if endpointURL != "" {
		m.relayEndpointURL = endpointURL
	}
	m.relayError = errMsg
	onRelayChanged := m.onRelayStateChanged
	m.mu.Unlock()
	if changed {
		m.emitChanged()
	}
	if prevConnected != connected && onRelayChanged != nil && !m.closed.Load() {
		go onRelayChanged(connected)
	}
}

func (m *Manager) emitChanged() {
	if m.emitFn != nil {
		// Emit connect:changed only; desktop UI refreshes Connect status via StarHelmConnect.onBackendEvent
		// without forcing a versionless state:changed full Snapshot() reload that bypasses StateVersion.
		m.emitFn("connect:changed", nil)
	}
}

// --- Desktop Remote Bridge HTTP / WebSocket Handler ---

func (m *Manager) bridgeHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", m.handleBridgeHealth)
	mux.HandleFunc("/pair", m.handleBridgePair)
	mux.HandleFunc("/api/handshake", m.handleBridgeHandshake)
	mux.HandleFunc("/api/rpc", m.handleBridgeRPC)
	mux.HandleFunc("/ws", m.handleBridgeWS)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != "" && r.Header.Get("Upgrade") == "" {
			w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-StarHelm-Device-Pub, X-StarHelm-Ts, X-StarHelm-Nonce, X-StarHelm-Sig, X-StarHelm-Pair-Proof")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		mux.ServeHTTP(w, r)
	})
}

func (m *Manager) handleBridgeHealth(w http.ResponseWriter, r *http.Request) {
	m.mu.RLock()
	hostID := m.hostID
	hostName := m.hostName
	m.mu.RUnlock()
	writeBridgeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"hostId":       hostID,
		"hostName":     hostName,
		"serverTimeMs": m.nowMs(),
	})
}

func (m *Manager) handleBridgePair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	m.mu.RLock()
	peerOnly := m.peerRelayOnly
	m.mu.RUnlock()
	if peerOnly {
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{
			"error": "移动连接未开启，仅允许同同步空间桌面节点通信",
			"code":  "mobile_connect_disabled",
		})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 256*1024)
	var env connectproto.PairRequestEnvelope
	if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeBridgeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "body_too_large", "code": "body_too_large"})
			return
		}
		writeBridgeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid pair envelope"})
		return
	}

	m.mu.RLock()
	slot := m.pairSlot
	hostID := m.hostID
	hostName := m.hostName
	hostPub := m.hostPub
	hostPriv := m.hostPriv
	m.mu.RUnlock()

	if slot == nil || m.nowFn().After(slot.expiresAt) {
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{"error": "配对二维码已过期，请在电脑端刷新二维码", "code": "pair_expired"})
		return
	}
	if env.HostID != "" && !strings.EqualFold(env.HostID, hostID) {
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{"error": "hostId 不匹配"})
		return
	}

	plain, err := connectproto.DecryptPairPayload(slot.xPriv, hostID, env.ClientXPubB64, env.NonceB64, env.CiphertextB64)
	if err != nil {
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{"error": "配对报文解密失败", "code": "decrypt_failed"})
		return
	}
	var body connectproto.PairRequestBody
	if err := json.Unmarshal(plain, &body); err != nil {
		writeBridgeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid pair body"})
		return
	}
	if body.PairCode != slot.pairCode {
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{"error": "配对码无效"})
		return
	}
	nowMs := m.nowMs()
	if err := m.replay.ValidateClock(nowMs, body.TsMs); err != nil {
		writeBridgeJSON(w, http.StatusUnauthorized, connectproto.ClockSkewErrorBody{
			Error: "clock skew", Code: "clock_skew", ServerTimeMs: nowMs,
		})
		return
	}
	devPubBytes, err := connectproto.DecodeB64(body.DevicePubKey)
	if err != nil || len(devPubBytes) != ed25519.PublicKeySize {
		writeBridgeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid device public key"})
		return
	}
	devSigBytes, err := connectproto.DecodeB64(body.SignatureB64)
	if err != nil || len(devSigBytes) != ed25519.SignatureSize {
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{"error": "invalid device signature"})
		return
	}
	sigMsg := []byte(fmt.Sprintf("starhelm-pair-v1|%s|%s|%s|%s|%d|%s", hostID, body.PairCode, body.DevicePubKey, body.ClientXPubB64, body.TsMs, body.Nonce))
	if !ed25519.Verify(ed25519.PublicKey(devPubBytes), sigMsg, devSigBytes) {
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{"error": "设备签名校验失败"})
		return
	}
	// Record replay nonce strictly AFTER pairCode + Ed25519 signature verification succeed.
	if err := m.replay.CheckAt(m.nowMs(), body.TsMs, "pairbody:"+body.Nonce); err != nil {
		if errors.Is(err, connectproto.ErrClockSkew) {
			writeBridgeJSON(w, http.StatusUnauthorized, connectproto.ClockSkewErrorBody{
				Error: "clock skew", Code: "clock_skew", ServerTimeMs: m.nowMs(),
			})
			return
		}
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
		return
	}

	devPub := ed25519.PublicKey(devPubBytes)
	fp := connectproto.PubKeyFingerprint(devPub)
	code6 := connectproto.ConfirmCode6(hostPub, devPub, body.PairCode)

	if preExisting, _ := m.store.GetPairedMobileDeviceByPubKey(r.Context(), body.DevicePubKey); preExisting != nil && normalizePeerRole(preExisting.Role) == PeerRoleDesktopPeer {
		writeBridgeJSON(w, http.StatusConflict, map[string]any{
			"error": "该公钥已注册为同空间电脑端节点，不能作为手机设备配对",
			"code":  "peer_role_conflict",
		})
		return
	}

	// Atomically verify & claim/consume the single-use pairing slot under m.mu.Lock() to prevent TOCTOU races.
	if slot.requireCode6 {
		decCh := make(chan bool, 1)
		apID := "pair_" + uuid.NewString()[:8]
		m.mu.Lock()
		if m.pairSlot != slot || m.nowFn().After(slot.expiresAt) {
			m.mu.Unlock()
			writeBridgeJSON(w, http.StatusForbidden, map[string]any{"error": "配对二维码已过期或已被使用，请在电脑端刷新二维码", "code": "pair_expired"})
			return
		}
		if m.pendingPair != nil {
			m.mu.Unlock()
			writeBridgeJSON(w, http.StatusConflict, map[string]any{"error": "已有配对请求正在等待确认，请稍后再试", "code": "pair_in_progress"})
			return
		}
		m.pendingPair = &pendingPairState{
			approval: domain.PendingPairApproval{
				ID:           apID,
				DeviceName:   fallbackName(body.DeviceName, "StarHelm 手机"),
				Platform:     fallbackName(body.Platform, "mobile"),
				Fingerprint:  fp[:12],
				ConfirmCode6: code6,
				ExpiresAt:    slot.expiresAt,
			},
			devicePub: body.DevicePubKey,
			accountID: body.AccountID,
			decision:  decCh,
		}
		m.mu.Unlock()
		m.emitChanged()

		approved := false
		waitTimer := time.NewTimer(time.Until(slot.expiresAt))
		select {
		case approved = <-decCh:
			waitTimer.Stop()
		case <-waitTimer.C:
			approved = false
		case <-r.Context().Done():
			waitTimer.Stop()
			approved = false
		}
		m.mu.Lock()
		if m.pendingPair != nil && m.pendingPair.approval.ID == apID {
			m.pendingPair = nil
		}
		slotStillValid := false
		if approved && m.pairSlot == slot {
			m.pairSlot = nil
			slotStillValid = true
		}
		m.mu.Unlock()
		m.emitChanged()
		if !approved || !slotStillValid {
			writeBridgeJSON(w, http.StatusForbidden, connectproto.PairResponseBody{
				Status:       "rejected",
				HostID:       hostID,
				HostName:     hostName,
				HostPubKey:   connectproto.EncodeB64(hostPub),
				ServerTimeMs: m.nowMs(),
				Error:        "电脑端拒绝或未确认配对",
			})
			return
		}
	} else {
		m.mu.Lock()
		if m.pairSlot != slot || m.nowFn().After(slot.expiresAt) {
			m.mu.Unlock()
			writeBridgeJSON(w, http.StatusForbidden, map[string]any{"error": "配对二维码已过期或已被使用，请在电脑端刷新二维码", "code": "pair_expired"})
			return
		}
		// Single-use pairing code consumed atomically BEFORE unlocking!
		m.pairSlot = nil
		m.mu.Unlock()
	}

	now := m.nowFn().UTC()
	devID := "mob_" + uuid.NewString()[:8]
	existing, _ := m.store.GetPairedMobileDeviceByPubKey(r.Context(), body.DevicePubKey)
	if existing != nil {
		if normalizePeerRole(existing.Role) == PeerRoleDesktopPeer {
			writeBridgeJSON(w, http.StatusConflict, map[string]any{
				"error": "该公钥已注册为同空间电脑端节点，不能作为手机设备配对",
				"code":  "peer_role_conflict",
			})
			return
		}
		devID = existing.ID
	}
	dev := domain.PairedMobileDevice{
		ID:               devID,
		DevicePubKey:     body.DevicePubKey,
		Fingerprint:      fp,
		Name:             fallbackName(body.DeviceName, "StarHelm 手机"),
		Platform:         fallbackName(body.Platform, "mobile"),
		Role:             PeerRoleMobile,
		AccountID:        strings.TrimSpace(body.AccountID),
		NotifyCheckpoint: true,
		NotifyDone:       true,
		NotifyCodeReview: true,
		PairedAt:         now,
		LastSeenAt:       &now,
	}
	if existing != nil {
		dev.SpaceID = existing.SpaceID
		dev.HostID = existing.HostID
		dev.PushToken = existing.PushToken
		dev.PushChannel = existing.PushChannel
		dev.DNDStart = existing.DNDStart
		dev.DNDEnd = existing.DNDEnd
		dev.NotifyCheckpoint = existing.NotifyCheckpoint
		dev.NotifyDone = existing.NotifyDone
		dev.NotifyCodeReview = existing.NotifyCodeReview
		if !existing.PairedAt.IsZero() {
			dev.PairedAt = existing.PairedAt
		}
		if dev.AccountID == "" {
			dev.AccountID = existing.AccountID
		}
	}
	if err := m.store.UpsertPairedMobileDevice(r.Context(), dev); err != nil {
		writeBridgeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	// Sync updated authorized device pubkey list to Relay immediately & invalidate pairCodeHash!
	m.syncStateToRelay(r.Context())
	m.emitChanged()
	m.mu.RLock()
	onPaired := m.OnMobileDevicePaired
	m.mu.RUnlock()
	if onPaired != nil {
		onPaired(r.Context(), dev)
	}

	hostSig := ed25519.Sign(hostPriv, []byte(fmt.Sprintf("starhelm-pair-ok-v1|%s|%s|%s|%s", hostID, body.DevicePubKey, devID, code6)))
	writeBridgeJSON(w, http.StatusOK, connectproto.PairResponseBody{
		Status:       "paired",
		DeviceID:     devID,
		HostID:       hostID,
		HostName:     hostName,
		HostPubKey:   connectproto.EncodeB64(hostPub),
		ConfirmCode6: code6,
		HostSigB64:   connectproto.EncodeB64(hostSig),
		ServerTimeMs: m.nowMs(),
	})
}

func (m *Manager) handleBridgeHandshake(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64*1024)
	var req connectproto.HandshakeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeBridgeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "body_too_large", "code": "body_too_large"})
			return
		}
		writeBridgeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid handshake request"})
		return
	}
	nowMs := m.nowMs()
	if err := m.replay.ValidateClock(nowMs, req.TsMs); err != nil {
		writeBridgeJSON(w, http.StatusUnauthorized, connectproto.ClockSkewErrorBody{
			Error: "clock skew", Code: "clock_skew", ServerTimeMs: nowMs,
		})
		return
	}

	dev, err := m.store.GetPairedMobileDeviceByPubKey(r.Context(), req.DevicePubKey)
	if err != nil || dev == nil {
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{"error": "设备未授权，请重新扫码配对", "code": "device_revoked"})
		return
	}

	m.mu.RLock()
	peerOnly := m.peerRelayOnly
	hostID := m.hostID
	hostPub := m.hostPub
	hostPriv := m.hostPriv
	m.mu.RUnlock()
	if peerOnly && normalizePeerRole(dev.Role) != PeerRoleDesktopPeer {
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{
			"error": "移动连接未开启，仅允许同同步空间桌面节点通信",
			"code":  "mobile_connect_disabled",
		})
		return
	}

	devPubBytes, err := connectproto.DecodeB64(req.DevicePubKey)
	if err != nil || len(devPubBytes) != ed25519.PublicKeySize {
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{"error": "invalid device pubkey"})
		return
	}
	sigBytes, err := connectproto.DecodeB64(req.SignatureB64)
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{"error": "invalid signature"})
		return
	}
	clientMsg := []byte(fmt.Sprintf("starhelm-hs-req-v1|%s|%s|%s|%d|%s", hostID, req.DevicePubKey, req.ClientXPubB64, req.TsMs, req.Nonce))
	if !ed25519.Verify(ed25519.PublicKey(devPubBytes), clientMsg, sigBytes) {
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{"error": "握手签名验证失败"})
		return
	}
	// Record replay nonce strictly AFTER device authorization + Ed25519 signature verification succeed.
	if err := m.replay.CheckAt(m.nowMs(), req.TsMs, "hs:"+req.Nonce); err != nil {
		if errors.Is(err, connectproto.ErrClockSkew) {
			writeBridgeJSON(w, http.StatusUnauthorized, connectproto.ClockSkewErrorBody{
				Error: "clock skew", Code: "clock_skew", ServerTimeMs: m.nowMs(),
			})
			return
		}
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
		return
	}

	clientXBytes, err := connectproto.DecodeB64(req.ClientXPubB64)
	if err != nil {
		writeBridgeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid client x25519 key"})
		return
	}
	clientXPub, err := ecdh.X25519().NewPublicKey(clientXBytes)
	if err != nil {
		writeBridgeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid client x25519 key"})
		return
	}
	hostXPriv, err := connectproto.GenerateX25519Keypair()
	if err != nil {
		writeBridgeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	shared, err := hostXPriv.ECDH(clientXPub)
	if err != nil {
		writeBridgeJSON(w, http.StatusBadRequest, map[string]any{"error": "ecdh failed"})
		return
	}
	transcriptHash := connectproto.HandshakeTranscriptHashWithFlags(hostID, hostPub, ed25519.PublicKey(devPubBytes), clientXBytes, hostXPriv.PublicKey().Bytes(), req.TsMs, req.Nonce, req.BindReqNonce)
	c2sKey, s2cKey, err := connectproto.DeriveSessionKeys(shared, transcriptHash)
	if err != nil {
		writeBridgeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	rxAEAD, err := connectproto.NewAESGCMAEAD(c2sKey)
	if err != nil {
		writeBridgeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	txAEAD, err := connectproto.NewAESGCMAEAD(s2cKey)
	if err != nil {
		writeBridgeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	sid, _ := connectproto.RandomToken(16)
	tok, _ := connectproto.RandomToken(24)
	exp := m.nowFn().UTC().Add(SessionTTL)
	role := normalizePeerRole(dev.Role)
	purpose := ""
	if role == PeerRoleDesktopPeer && strings.EqualFold(strings.TrimSpace(req.Purpose), "ws") {
		purpose = "ws"
	}
	sess := &mobileSession{
		sessionID:    sid,
		token:        tok,
		deviceID:     dev.ID,
		devicePubKey: req.DevicePubKey,
		role:         role,
		purpose:      purpose,
		spaceID:      strings.TrimSpace(dev.SpaceID),
		c2sKey:       c2sKey,
		s2cKey:       s2cKey,
		rxAEAD:       rxAEAD,
		txAEAD:       txAEAD,
		bindReqNonce: req.BindReqNonce,
		expiresAt:    exp,
	}

	// Enforce separate concurrent session limits per role (5 mobile + 8 desktop_peer)
	// so desktop peer connections never starve mobile devices.
	// For desktop_peer, isolate dedicated "ws" live-screen stream sessions from RPC sessions so
	// HTTP RPC re-handshakes never tear down live terminal streams (and WS rekeys never break RPCs).
	var evicted []*mobileSession
	m.mu.Lock()
	if m.peerRelayOnly && role != PeerRoleDesktopPeer {
		m.mu.Unlock()
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{
			"error": "移动连接未开启，仅允许同同步空间桌面节点通信",
			"code":  "mobile_connect_disabled",
		})
		return
	}
	for oldID, old := range m.sessions {
		expired := m.nowFn().After(old.expiresAt)
		samePub := old.devicePubKey == req.DevicePubKey
		shouldEvict := expired
		if samePub {
			if role == PeerRoleDesktopPeer {
				shouldEvict = old.purpose == purpose
			} else {
				shouldEvict = true
			}
		}
		if shouldEvict {
			evicted = append(evicted, old)
			delete(m.sessions, oldID)
		}
	}
	roleCount := 0
	if role == PeerRoleDesktopPeer {
		seenPeers := make(map[string]bool)
		for _, old := range m.sessions {
			if normalizePeerRole(old.role) == PeerRoleDesktopPeer && old.devicePubKey != req.DevicePubKey {
				seenPeers[old.devicePubKey] = true
			}
		}
		roleCount = len(seenPeers)
	} else {
		for _, old := range m.sessions {
			if normalizePeerRole(old.role) == role {
				roleCount++
			}
		}
	}
	limit := MaxConcurrentMobileDevices
	limitErrMsg := "同时在线的移动设备已达上限（5 台）"
	if role == PeerRoleDesktopPeer {
		limit = MaxConcurrentDesktopPeers
		limitErrMsg = "同时在线的桌面节点已达上限（8 台）"
	}
	if roleCount >= limit {
		m.mu.Unlock()
		for _, old := range evicted {
			old.mu.Lock()
			cancel := old.wsCancel
			old.mu.Unlock()
			if cancel != nil {
				cancel()
			}
		}
		writeBridgeJSON(w, http.StatusTooManyRequests, map[string]any{
			"error": limitErrMsg,
			"code":  "max_devices_reached",
		})
		return
	}
	m.sessions[sid] = sess
	m.mu.Unlock()

	for _, old := range evicted {
		old.mu.Lock()
		cancel := old.wsCancel
		old.mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}

	now := m.nowFn().UTC()
	dev.LastSeenAt = &now
	_ = m.store.UpsertPairedMobileDevice(r.Context(), *dev)

	hostSig := ed25519.Sign(hostPriv, transcriptHash)
	writeBridgeJSON(w, http.StatusOK, connectproto.HandshakeResponse{
		SessionID:    sid,
		Token:        tok,
		HostXPubB64:  connectproto.EncodeB64(hostXPriv.PublicKey().Bytes()),
		HostSigB64:   connectproto.EncodeB64(hostSig),
		ExpiresAtMs:  exp.UnixMilli(),
		ServerTimeMs: m.nowMs(),
		BindReqNonce: req.BindReqNonce,
		DualSession:  role == PeerRoleDesktopPeer,
	})
}

func (m *Manager) authenticateSession(r *http.Request, sessionID string) (*mobileSession, error) {
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	tok := strings.TrimPrefix(auth, "Bearer ")
	if tok == auth {
		tok = strings.TrimSpace(r.URL.Query().Get("token"))
	}
	m.mu.RLock()
	sess := m.sessions[strings.TrimSpace(sessionID)]
	m.mu.RUnlock()
	if sess == nil || tok == "" || subtle.ConstantTimeCompare([]byte(sess.token), []byte(tok)) != 1 {
		return nil, errors.New("session_expired")
	}
	if m.nowFn().After(sess.expiresAt) {
		m.mu.Lock()
		delete(m.sessions, sess.sessionID)
		m.mu.Unlock()
		return nil, errors.New("session_expired")
	}
	return sess, nil
}

func (m *Manager) handleBridgeRPC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, connectproto.MaxHTTPBodyBytes)
	var env connectproto.EncryptedHTTPEnvelope
	if err := json.NewDecoder(r.Body).Decode(&env); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeBridgeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"error": "body_too_large", "code": "body_too_large"})
			return
		}
		writeBridgeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid envelope"})
		return
	}
	nowMs := m.nowMs()
	if err := m.replay.ValidateClock(nowMs, env.TsMs); err != nil {
		writeBridgeJSON(w, http.StatusUnauthorized, connectproto.ClockSkewErrorBody{
			Error: "clock skew", Code: "clock_skew", ServerTimeMs: nowMs,
		})
		return
	}

	sess, err := m.authenticateSession(r, env.SessionID)
	if err != nil {
		writeBridgeJSON(w, http.StatusUnauthorized, map[string]any{"error": "session expired", "code": "session_expired"})
		return
	}
	m.mu.RLock()
	peerOnly := m.peerRelayOnly
	m.mu.RUnlock()
	if peerOnly && normalizePeerRole(sess.role) != PeerRoleDesktopPeer {
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{
			"error": "移动连接未开启，仅允许同同步空间桌面节点通信",
			"code":  "mobile_connect_disabled",
		})
		return
	}

	nonce, err := connectproto.DecodeB64(env.NonceB64)
	if err != nil || len(nonce) != 12 {
		writeBridgeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid nonce"})
		return
	}
	ct, err := connectproto.DecodeB64(env.CiphertextB64)
	if err != nil {
		writeBridgeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid ciphertext"})
		return
	}
	aad := []byte(fmt.Sprintf("%s|%d", env.SessionID, env.TsMs))
	var plain []byte
	if sess.rxAEAD != nil {
		plain, err = connectproto.DecryptWithAEAD(sess.rxAEAD, nonce, ct, aad)
	} else {
		plain, err = connectproto.DecryptAESGCM(sess.c2sKey, nonce, ct, aad)
	}
	if err != nil {
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{"error": "decryption failed", "code": "decrypt_failed"})
		return
	}
	// Record replay nonce strictly AFTER session authentication + AEAD decryption succeed.
	if err := m.replay.CheckAt(m.nowMs(), env.TsMs, "rpc:"+env.SessionID+":"+env.NonceB64); err != nil {
		if errors.Is(err, connectproto.ErrClockSkew) {
			writeBridgeJSON(w, http.StatusUnauthorized, connectproto.ClockSkewErrorBody{
				Error: "clock skew", Code: "clock_skew", ServerTimeMs: m.nowMs(),
			})
			return
		}
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error()})
		return
	}

	var rpcReq connectproto.MobileRPCRequest
	if err := json.Unmarshal(plain, &rpcReq); err != nil {
		writeBridgeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid rpc json"})
		return
	}

	rpcResp := m.executePeerRPC(r.Context(), sess.devicePubKey, sess.role, rpcReq)
	respBytes, err := json.Marshal(rpcResp)
	if err != nil {
		writeBridgeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	respNonce, err := connectproto.RandomNonce96()
	if err != nil {
		writeBridgeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	respTs := m.nowMs()
	var respAAD []byte
	if sess.bindReqNonce {
		respAAD = []byte(fmt.Sprintf("%s|%d|%s", env.SessionID, respTs, env.NonceB64))
	} else {
		respAAD = []byte(fmt.Sprintf("%s|%d", env.SessionID, respTs))
	}
	var respCT []byte
	if sess.txAEAD != nil {
		respCT, err = connectproto.EncryptWithAEAD(sess.txAEAD, respNonce, respBytes, respAAD)
	} else {
		respCT, err = connectproto.EncryptAESGCM(sess.s2cKey, respNonce, respBytes, respAAD)
	}
	if err != nil {
		writeBridgeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	statusCode := http.StatusOK
	if rpcResp.Code == "forbidden_rpc" {
		statusCode = http.StatusForbidden
	}
	writeBridgeJSON(w, statusCode, connectproto.EncryptedHTTPEnvelope{
		SessionID:     env.SessionID,
		TsMs:          respTs,
		NonceB64:      connectproto.EncodeB64(respNonce),
		CiphertextB64: connectproto.EncodeB64(respCT),
	})
}

func (m *Manager) handleBridgeWS(w http.ResponseWriter, r *http.Request) {
	sid := strings.TrimSpace(r.URL.Query().Get("sid"))
	sess, err := m.authenticateSession(r, sid)
	if err != nil {
		writeBridgeJSON(w, http.StatusUnauthorized, map[string]any{"error": "session expired", "code": "session_expired"})
		return
	}
	m.mu.RLock()
	peerOnly := m.peerRelayOnly
	m.mu.RUnlock()
	if peerOnly && normalizePeerRole(sess.role) != PeerRoleDesktopPeer {
		writeBridgeJSON(w, http.StatusForbidden, map[string]any{
			"error": "移动连接未开启，仅允许同同步空间桌面节点通信",
			"code":  "mobile_connect_disabled",
		})
		return
	}
	lastSeq, _ := strconv.ParseUint(strings.TrimSpace(r.URL.Query().Get("lastSeq")), 10, 64)

	// P0-1: Each X25519 session keypair permits at most ONE WebSocket stream so AES-256-GCM
	// monotonic counter nonces (DirServerToClient / DirClientToServer) can NEVER be reused.
	sess.mu.Lock()
	if sess.wsUsed {
		sess.mu.Unlock()
		writeBridgeJSON(w, http.StatusUnauthorized, map[string]any{
			"error": "session rekey required",
			"code":  "session_rekey_required",
		})
		return
	}
	sess.wsUsed = true
	prevDone := sess.wsDone
	if sess.wsCancel != nil {
		sess.wsCancel()
	}
	sess.mu.Unlock()

	if prevDone != nil {
		select {
		case <-prevDone:
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
			return
		}
	}

	wsConn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	wsConn.SetReadLimit(connectproto.MaxFramePayloadBytes * 2)

	wsCtx, wsCancel := context.WithCancel(r.Context())
	sendCh := make(chan connectproto.MobileWSEvent, 128)
	wsDone := make(chan struct{})

	// Replay missed events from 500-event ring buffer BEFORE publishing sess.wsSendCh,
	// while sendCh is exclusively owned and guaranteed empty. This preserves strict replay-before-live
	// ordering and prevents concurrent publishEvent() bursts from filling sendCh and deadlocking
	// before the writer goroutine starts.
	var lastReplayedSeq uint64
	var resyncQueued bool
	if lastSeq > 0 {
		missed, gap, snapshotSeq := m.missedEventsSince(lastSeq)
		lastReplayedSeq = snapshotSeq
		enqueueResync := func() bool {
			for draining := true; draining; {
				select {
				case <-sendCh:
				default:
					draining = false
				}
			}
			if len(sendCh) >= cap(sendCh) {
				return false
			}
			select {
			case sendCh <- connectproto.MobileWSEvent{Type: "resync_required", TsMs: m.nowMs()}:
				resyncQueued = true
				return true
			case <-wsCtx.Done():
				return false
			}
		}
		if gap || len(missed) > cap(sendCh) {
			if !enqueueResync() {
				wsCancel()
				_ = wsConn.CloseNow()
				return
			}
		} else {
			overflow := false
			for _, ev := range missed {
				if len(sendCh) >= cap(sendCh) {
					overflow = true
					break
				}
				select {
				case sendCh <- ev:
					if ev.Seq > lastReplayedSeq {
						lastReplayedSeq = ev.Seq
					}
				case <-wsCtx.Done():
					wsCancel()
					_ = wsConn.CloseNow()
					return
				default:
					overflow = true
				}
				if overflow {
					break
				}
			}
			if overflow {
				if !enqueueResync() {
					wsCancel()
					_ = wsConn.CloseNow()
					return
				}
			}
		}
	}

	m.mu.RLock()
	handoffHook := m.wsReplayHandoffHook
	m.mu.RUnlock()
	if handoffHook != nil {
		handoffHook()
	}

	sess.mu.Lock()
	sess.wsCancel = wsCancel
	sess.wsSendCh = sendCh
	sess.wsDone = wsDone
	sess.connected = true
	sess.lastC2S = 0
	sess.nextS2C = 0
	sess.watchedTaskID = ""
	sess.needFullScreen = false
	sess.peerScreenSeq = 0
	sess.peerScreenMainHash = ""
	sess.peerScreenTruncated = false
	sess.mu.Unlock()

	applyPeerWatch := func(reqCtx context.Context, rawTaskID, rawSyncKey string) {
		tid := strings.TrimSpace(rawTaskID)
		sk := strings.TrimSpace(rawSyncKey)
		resolved := ""
		if tid != "" || sk != "" {
			resolved = m.resolveTaskIDFromPayload(reqCtx, tid, sk)
		}
		sess.mu.Lock()
		sess.watchedTaskID = resolved
		sess.needFullScreen = false
		sess.peerScreenSeq = 0
		sess.peerScreenMainHash = ""
		sess.peerScreenTruncated = false
		sess.mu.Unlock()
		m.notifyRemoteWatchChanged()

		ackEv := connectproto.MobileWSEvent{
			Type: "watch_ack",
			Payload: map[string]any{
				"taskId": resolved,
				"active": resolved != "",
			},
			TsMs: m.nowMs(),
		}
		select {
		case sendCh <- ackEv:
		default:
		}
		if resolved != "" && m.screenFn != nil {
			sCtx, sCancel := context.WithTimeout(reqCtx, 2*time.Second)
			scr, seq := m.screenFn(sCtx, resolved)
			sCancel()
			if scr != "" {
				const maxPeerFullScreenBytes = 512 * 1024
				truncated := false
				if len(scr) > maxPeerFullScreenBytes {
					scr = trimMobileScreenTail(scr, maxPeerFullScreenBytes)
					truncated = true
				}
				initEv := connectproto.MobileWSEvent{
					Seq:   0,
					Type:  "event",
					Event: "task:screen",
					Payload: map[string]any{
						"taskId": resolved,
						"screen": scr,
						"seq":    seq,
					},
					TsMs: m.nowMs(),
				}
				select {
				case sendCh <- initEv:
					sess.mu.Lock()
					if sess.watchedTaskID == resolved {
						sess.peerScreenSeq = seq
						sess.peerScreenMainHash = ""
						sess.peerScreenTruncated = truncated
					}
					sess.mu.Unlock()
				default:
					sess.mu.Lock()
					sess.needFullScreen = true
					sess.mu.Unlock()
				}
			}
		}
	}

	if normalizePeerRole(sess.role) == PeerRoleDesktopPeer {
		qTaskID := strings.TrimSpace(r.URL.Query().Get("watchTaskId"))
		qSyncKey := strings.TrimSpace(r.URL.Query().Get("watchSyncKey"))
		if qTaskID != "" || qSyncKey != "" {
			applyPeerWatch(wsCtx, qTaskID, qSyncKey)
		}
	}

	// Close the replay-to-live handoff drop window: if any event published between
	// missedEventsSince() and sess.wsSendCh attachment, notify the client to resync.
	if lastSeq > 0 && !resyncQueued {
		m.evMu.Lock()
		curEvSeq := m.evSeq
		m.evMu.Unlock()
		if curEvSeq > lastReplayedSeq {
			resyncEv := connectproto.MobileWSEvent{Type: "resync_required", TsMs: m.nowMs()}
			select {
			case sendCh <- resyncEv:
			default:
				select {
				case <-sendCh:
				default:
				}
				select {
				case sendCh <- resyncEv:
				default:
				}
			}
		}
	}
	m.emitChanged()

	defer func() {
		wsCancel()
		select {
		case <-wsDone:
		case <-time.After(1 * time.Second):
		}
		sess.mu.Lock()
		wasWatching := sess.watchedTaskID != ""
		if sess.wsSendCh == sendCh {
			sess.connected = false
			sess.wsSendCh = nil
			sess.wsCancel = nil
			sess.watchedTaskID = ""
			sess.needFullScreen = false
		}
		sess.mu.Unlock()
		if wasWatching {
			m.notifyRemoteWatchChanged()
		}
		_ = wsConn.CloseNow()
		m.emitChanged()
	}()

	// Writer goroutine (encrypts every outbound event with strict monotonic S2C counter nonce + 20s ping)
	go func() {
		defer close(wsDone)
		pingTk := time.NewTicker(20 * time.Second)
		defer pingTk.Stop()
		for {
			select {
			case <-wsCtx.Done():
				return
			case <-pingTk.C:
				select {
				case sendCh <- connectproto.MobileWSEvent{Type: "ping", TsMs: m.nowMs()}:
				default:
				}
			case ev := <-sendCh:
				raw, _ := json.Marshal(ev)
				sess.mu.Lock()
				sess.nextS2C++
				frameSeq := sess.nextS2C
				sess.mu.Unlock()
				var (
					ct     []byte
					encErr error
				)
				s2cNonce := connectproto.CounterNonce(connectproto.DirServerToClient, frameSeq)
				if sess.txAEAD != nil {
					ct, encErr = connectproto.EncryptWithAEAD(sess.txAEAD, s2cNonce, raw, []byte(sess.sessionID))
				} else {
					ct, encErr = connectproto.EncryptAESGCM(sess.s2cKey, s2cNonce, raw, []byte(sess.sessionID))
				}
				if encErr != nil {
					wsCancel()
					return
				}
				frameBytes, _ := json.Marshal(connectproto.EncryptedWSFrame{
					Seq:           frameSeq,
					CiphertextB64: connectproto.EncodeB64(ct),
				})
				wCtx, wCancel := context.WithTimeout(wsCtx, 10*time.Second)
				wErr := wsConn.Write(wCtx, websocket.MessageText, frameBytes)
				wCancel()
				if wErr != nil || ev.Type == "revoked" {
					wsCancel()
					return
				}
			}
		}
	}()

	// Reader loop (validates strictly monotonic C2S counter nonce to prevent replay/reordering)
	for {
		rCtx, rCancel := context.WithTimeout(wsCtx, 35*time.Second)
		_, rawFrame, rErr := wsConn.Read(rCtx)
		rCancel()
		if rErr != nil {
			return
		}
		var frame connectproto.EncryptedWSFrame
		if err := json.Unmarshal(rawFrame, &frame); err != nil {
			return
		}
		sess.mu.Lock()
		if frame.Seq <= sess.lastC2S {
			sess.mu.Unlock()
			return // replay or out-of-order frame rejected!
		}
		sess.lastC2S = frame.Seq
		sess.mu.Unlock()

		ct, err := connectproto.DecodeB64(frame.CiphertextB64)
		if err != nil {
			return
		}
		c2sNonce := connectproto.CounterNonce(connectproto.DirClientToServer, frame.Seq)
		var pt []byte
		if sess.rxAEAD != nil {
			pt, err = connectproto.DecryptWithAEAD(sess.rxAEAD, c2sNonce, ct, []byte(sess.sessionID))
		} else {
			pt, err = connectproto.DecryptAESGCM(sess.c2sKey, c2sNonce, ct, []byte(sess.sessionID))
		}
		if err != nil {
			return
		}
		var ev connectproto.MobileWSEvent
		if json.Unmarshal(pt, &ev) == nil {
			switch ev.Type {
			case "ping":
				select {
				case sendCh <- connectproto.MobileWSEvent{Type: "pong", TsMs: m.nowMs()}:
				default:
				}
			case "watch_task":
				if normalizePeerRole(sess.role) == PeerRoleDesktopPeer {
					var wt, wsk string
					if mp, ok := ev.Payload.(map[string]any); ok {
						wt, _ = mp["taskId"].(string)
						wsk, _ = mp["syncKey"].(string)
					}
					applyPeerWatch(wsCtx, wt, wsk)
				}
			}
		}
	}
}

// --- Event Broadcast, 100ms Terminal Frame Coalescing & Offline Push Dispatch ---

// BroadcastDesktopEvent forwards desktop scheduler/codereview events to all connected mobile sessions
// and streams low-latency live terminal deltas directly to watching same-space desktop peers.
// High-frequency mobile terminal screen events are coalesced in 100ms windows to preserve mobile battery & 60fps UI.
func (m *Manager) BroadcastDesktopEvent(event string, payload any) {
	m.mu.RLock()
	running := m.running
	peerOnly := m.peerRelayOnly
	m.mu.RUnlock()
	if !running {
		return
	}
	if event == "task:screen" || event == "pty:data" {
		var tid string
		switch mp := payload.(type) {
		case map[string]any:
			tid, _ = mp["taskId"].(string)
		case map[string]string:
			tid = mp["taskId"]
		}
		if tid != "" {
			if event == "task:screen" {
				m.forwardScreenToDesktopPeers(tid, payload)
			}
			if peerOnly {
				return
			}
			if m.countActiveMobileWSSessions() == 0 {
				return
			}
			m.evMu.Lock()
			wasEmpty := len(m.termPending) == 0
			m.termPending[tid] = payload
			m.evMu.Unlock()
			if wasEmpty && m.termWakeCh != nil {
				select {
				case m.termWakeCh <- struct{}{}:
				default:
				}
			}
			return
		}
	}
	if peerOnly {
		return
	}
	m.publishEvent(event, payload)
}

func (m *Manager) forwardScreenToDesktopPeers(taskID string, payload any) {
	m.mu.RLock()
	var watchers []*mobileSession
	for _, s := range m.sessions {
		if normalizePeerRole(s.role) != PeerRoleDesktopPeer {
			continue
		}
		s.mu.Lock()
		match := s.connected && s.wsSendCh != nil && s.watchedTaskID == taskID
		s.mu.Unlock()
		if match {
			watchers = append(watchers, s)
		}
	}
	m.mu.RUnlock()
	if len(watchers) == 0 {
		return
	}

	const maxPeerScreenBytes = 512 * 1024
	var (
		directPayload   any
		isDelta         bool
		isDockOnly      bool
		baseSeq         uint64
		incomingSeq     uint64
		incomingHash    string
		directTruncated bool
	)
	toUint64 := func(v any) uint64 {
		switch n := v.(type) {
		case uint64:
			return n
		case uint32:
			return uint64(n)
		case int64:
			if n > 0 {
				return uint64(n)
			}
		case int:
			if n > 0 {
				return uint64(n)
			}
		case float64:
			if n > 0 {
				return uint64(n)
			}
		}
		return 0
	}
	switch mp := payload.(type) {
	case map[string]any:
		isDelta, _ = mp["delta"].(bool)
		isDockOnly, _ = mp["dockOnly"].(bool)
		baseSeq = toUint64(mp["baseSeq"])
		incomingSeq = toUint64(mp["seq"])
		incomingHash, _ = mp["mainHash"].(string)
		if scr, ok := mp["screen"].(string); ok && len(scr) > maxPeerScreenBytes {
			cp := make(map[string]any, len(mp))
			for k, v := range mp {
				cp[k] = v
			}
			cp["screen"] = trimMobileScreenTail(scr, maxPeerScreenBytes)
			directTruncated = true
			directPayload = cp
		} else {
			directPayload = mp
		}
	case map[string]string:
		cp := make(map[string]any, len(mp))
		for k, v := range mp {
			if k == "screen" && len(v) > maxPeerScreenBytes {
				cp[k] = trimMobileScreenTail(v, maxPeerScreenBytes)
				directTruncated = true
			} else {
				cp[k] = v
			}
		}
		incomingHash = mp["mainHash"]
		directPayload = cp
	default:
		return
	}

	var fullPayload map[string]any
	var fullPayloadSeq uint64
	var fullPayloadTruncated bool
	var fullPayloadLoaded bool
	loadFullPayload := func() (map[string]any, uint64, bool) {
		if fullPayloadLoaded {
			return fullPayload, fullPayloadSeq, fullPayloadTruncated
		}
		fullPayloadLoaded = true
		if m.screenFn == nil {
			return nil, 0, false
		}
		sCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		scr, seq := m.screenFn(sCtx, taskID)
		cancel()
		if scr == "" {
			return nil, 0, false
		}
		trunc := false
		if len(scr) > maxPeerScreenBytes {
			scr = trimMobileScreenTail(scr, maxPeerScreenBytes)
			trunc = true
		}
		fp := map[string]any{
			"taskId": taskID,
			"screen": scr,
			"seq":    seq,
		}
		if incomingHash != "" && (isDelta || isDockOnly || !directTruncated) {
			fp["mainHash"] = incomingHash
		}
		fullPayload = fp
		fullPayloadSeq = seq
		fullPayloadTruncated = trunc
		return fullPayload, fullPayloadSeq, fullPayloadTruncated
	}

	nowMs := m.nowMs()
	for _, s := range watchers {
		s.mu.Lock()
		ch := s.wsSendCh
		active := s.connected && s.watchedTaskID == taskID
		needFull := s.needFullScreen
		peerSeq := s.peerScreenSeq
		peerHash := s.peerScreenMainHash
		peerTrunc := s.peerScreenTruncated
		s.mu.Unlock()
		if !active || ch == nil {
			continue
		}
		// Never forward an orphaned delta (baseSeq mismatch / truncated base) or mismatched dockOnly
		// frame that the receiving desktop UI would silently drop and wait to re-hydrate via HTTP!
		upgradeToFull := needFull
		if isDelta && (peerTrunc || baseSeq == 0 || peerSeq == 0 || peerSeq != baseSeq) {
			upgradeToFull = true
		}
		if isDockOnly && (peerHash == "" || incomingHash == "" || peerHash != incomingHash) {
			upgradeToFull = true
		}
		outPayload := directPayload
		sentFull := !isDelta && !isDockOnly
		sentSeq := incomingSeq
		sentHash := incomingHash
		sentTrunc := directTruncated
		if upgradeToFull {
			if fp, fpSeq, fpTrunc := loadFullPayload(); fp != nil {
				outPayload = fp
				sentFull = true
				sentSeq = fpSeq
				sentHash, _ = fp["mainHash"].(string)
				sentTrunc = fpTrunc
			} else if isDelta || isDockOnly {
				// Cannot materialize a valid base screen yet; mark needFullScreen instead of sending an unapplicable delta.
				s.mu.Lock()
				s.needFullScreen = true
				s.mu.Unlock()
				continue
			}
		}
		ev := connectproto.MobileWSEvent{
			Seq:     0,
			Type:    "event",
			Event:   "task:screen",
			Payload: outPayload,
			TsMs:    nowMs,
		}
		select {
		case ch <- ev:
			s.mu.Lock()
			if s.watchedTaskID == taskID {
				if sentFull {
					s.needFullScreen = false
					s.peerScreenSeq = sentSeq
					s.peerScreenMainHash = sentHash
					s.peerScreenTruncated = sentTrunc
				} else if isDelta {
					s.needFullScreen = false
					if sentSeq > 0 {
						s.peerScreenSeq = sentSeq
					}
					if sentHash != "" {
						s.peerScreenMainHash = sentHash
					}
				}
			}
			s.mu.Unlock()
		default:
			s.mu.Lock()
			s.needFullScreen = true
			s.mu.Unlock()
		}
	}
}

func trimMobileScreenTail(scr string, maxBytes int) string {
	if len(scr) <= maxBytes {
		return scr
	}
	cut := len(scr) - maxBytes
	if nl := strings.IndexByte(scr[cut:], '\n'); nl >= 0 && cut+nl+1 < len(scr) {
		return scr[cut+nl+1:]
	}
	// Walk forward to next valid UTF-8 rune boundary
	for cut < len(scr) && (scr[cut]&0xC0) == 0x80 {
		cut++
	}
	return scr[cut:]
}

func (m *Manager) flushCoalescedTerminalEvents() {
	if m.countActiveMobileWSSessions() == 0 {
		m.evMu.Lock()
		if len(m.termPending) > 0 {
			m.termPending = make(map[string]any)
		}
		m.evMu.Unlock()
		return
	}

	m.evMu.Lock()
	if len(m.termPending) == 0 {
		m.evMu.Unlock()
		return
	}
	batch := m.termPending
	m.termPending = make(map[string]any)
	m.evMu.Unlock()

	const maxMobileLiveScreenBytes = 48 * 1024

	for tid, payload := range batch {
		out := payload
		hasFullScreen := false
		var summary string

		switch mp := payload.(type) {
		case map[string]any:
			summary, _ = mp["summary"].(string)
			isDelta, _ := mp["delta"].(bool)
			isDockOnly, _ := mp["dockOnly"].(bool)
			if scr, ok := mp["screen"].(string); ok && scr != "" && !isDelta && !isDockOnly {
				hasFullScreen = true
				if len(scr) > maxMobileLiveScreenBytes {
					cp := make(map[string]any, len(mp))
					for k, v := range mp {
						cp[k] = v
					}
					cp["screen"] = trimMobileScreenTail(scr, maxMobileLiveScreenBytes)
					out = cp
				}
			}
		case map[string]string:
			summary = mp["summary"]
			if scr := mp["screen"]; scr != "" {
				hasFullScreen = true
				out = map[string]any{
					"taskId":  tid,
					"screen":  trimMobileScreenTail(scr, maxMobileLiveScreenBytes),
					"summary": summary,
				}
			}
		}

		// Desktop live streaming sends delta / dockOnly / pty:data frames without full "screen";
		// materialize the authoritative latest tail from scheduler so mobile ALWAYS renders live!
		if !hasFullScreen && m.screenFn != nil {
			sCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			scr, seq := m.screenFn(sCtx, tid)
			cancel()
			if scr != "" {
				out = map[string]any{
					"taskId":  tid,
					"screen":  trimMobileScreenTail(scr, maxMobileLiveScreenBytes),
					"seq":     seq,
					"summary": summary,
				}
			}
		}
		// Stream ephemeral live terminal screens directly to active mobile sessions without polluting evRing.
		m.streamLiveEventToMobileSessions("task:screen", out)
	}
}

func (m *Manager) streamLiveEventToMobileSessions(event string, payload any) {
	ev := connectproto.MobileWSEvent{
		Seq:     0,
		Type:    "event",
		Event:   event,
		Payload: payload,
		TsMs:    m.nowMs(),
	}
	m.mu.RLock()
	sessions := make([]*mobileSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		if normalizePeerRole(s.role) == PeerRoleMobile {
			sessions = append(sessions, s)
		}
	}
	m.mu.RUnlock()

	for _, s := range sessions {
		s.mu.Lock()
		ch := s.wsSendCh
		active := s.connected
		s.mu.Unlock()
		if active && ch != nil {
			select {
			case ch <- ev:
			default:
			}
		}
	}
}

func (m *Manager) publishEvent(event string, payload any) {
	m.evMu.Lock()
	m.evSeq++
	seq := m.evSeq
	ev := connectproto.MobileWSEvent{
		Seq:     seq,
		Type:    "event",
		Event:   event,
		Payload: payload,
		TsMs:    m.nowMs(),
	}
	if len(m.evRing) >= EventRingCapacity {
		copy(m.evRing, m.evRing[1:])
		m.evRing[len(m.evRing)-1] = bufferedEvent{seq: seq, event: ev}
	} else {
		m.evRing = append(m.evRing, bufferedEvent{seq: seq, event: ev})
	}
	m.evMu.Unlock()

	m.mu.RLock()
	sessions := make([]*mobileSession, 0, len(m.sessions))
	for _, s := range m.sessions {
		if normalizePeerRole(s.role) == PeerRoleMobile {
			sessions = append(sessions, s)
		}
	}
	m.mu.RUnlock()

	for _, s := range sessions {
		s.mu.Lock()
		ch := s.wsSendCh
		s.mu.Unlock()
		if ch != nil {
			select {
			case ch <- ev:
			default:
			}
		}
	}
}

func (m *Manager) missedEventsSince(lastSeq uint64) ([]connectproto.MobileWSEvent, bool, uint64) {
	m.evMu.Lock()
	defer m.evMu.Unlock()
	snapshotSeq := m.evSeq
	if len(m.evRing) == 0 {
		return nil, false, snapshotSeq
	}
	if lastSeq < m.evRing[0].seq-1 {
		return nil, true, snapshotSeq
	}
	var out []connectproto.MobileWSEvent
	for _, item := range m.evRing {
		if item.seq > lastSeq {
			out = append(out, item.event)
		}
	}
	return out, false, snapshotSeq
}

// resolveLocalFCMDispatcher loads and caches a desktop-local FCM HTTP v1 dispatcher from
// Settings -> fcmServiceAccountPath, env FCM_SERVICE_ACCOUNT_PATH / FCM_SERVICE_ACCOUNT_JSON,
// or the default %APPDATA%/StarHelm/fcm-service-account.json path when present.
func (m *Manager) resolveLocalFCMDispatcher(cc domain.ConnectConfig) (*relay.PushDispatcher, string) {
	if rawEnv := strings.TrimSpace(os.Getenv("FCM_SERVICE_ACCOUNT_JSON")); rawEnv != "" {
		cacheKey := "env-json:" + strconv.Itoa(len(rawEnv))
		m.fcmMu.Lock()
		if m.fcmKey == cacheKey && m.fcmDisp != nil {
			d := m.fcmDisp
			m.fcmMu.Unlock()
			return d, "env:FCM_SERVICE_ACCOUNT_JSON"
		}
		m.fcmMu.Unlock()

		disp, err := relay.NewPushDispatcher(relay.PushConfig{FCMServiceAccountJSON: rawEnv})
		if err != nil || !disp.FCMConfigured() {
			return nil, ""
		}
		m.fcmMu.Lock()
		m.fcmKey = cacheKey
		m.fcmDisp = disp
		m.fcmMu.Unlock()
		return disp, "env:FCM_SERVICE_ACCOUNT_JSON"
	}

	candidate := strings.TrimSpace(cc.FCMServiceAccountPath)
	if candidate == "" {
		candidate = strings.TrimSpace(os.Getenv("FCM_SERVICE_ACCOUNT_PATH"))
	}
	if candidate == "" {
		if cfgDir, err := os.UserConfigDir(); err == nil && strings.TrimSpace(cfgDir) != "" {
			defPath := filepath.Join(cfgDir, "StarHelm", "fcm-service-account.json")
			if st, err := os.Stat(defPath); err == nil && !st.IsDir() {
				candidate = defPath
			}
		}
	}
	if candidate == "" {
		m.fcmMu.Lock()
		m.fcmKey = ""
		m.fcmDisp = nil
		m.fcmMu.Unlock()
		return nil, ""
	}
	st, err := os.Stat(candidate)
	if err != nil || st.IsDir() {
		return nil, ""
	}
	cacheKey := fmt.Sprintf("file:%s:%d:%d", candidate, st.Size(), st.ModTime().UnixNano())
	m.fcmMu.Lock()
	if m.fcmKey == cacheKey && m.fcmDisp != nil {
		d := m.fcmDisp
		m.fcmMu.Unlock()
		return d, candidate
	}
	m.fcmMu.Unlock()

	disp, err := relay.NewPushDispatcher(relay.PushConfig{FCMServiceAccountPath: candidate})
	if err != nil || !disp.FCMConfigured() {
		return nil, ""
	}
	m.fcmMu.Lock()
	m.fcmKey = cacheKey
	m.fcmDisp = disp
	m.fcmMu.Unlock()
	return disp, candidate
}

func trimPushRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(r[:maxRunes])) + "…"
}

func cleanPushSnippet(raw string, maxRunes int) string {
	s := strings.ReplaceAll(raw, "\r\n", "\n")
	lines := strings.Split(s, "\n")
	var parts []string
	for _, ln := range lines {
		tr := strings.TrimSpace(ln)
		if tr == "" || strings.HasPrefix(tr, "```") || strings.HasPrefix(tr, "dingtalk:") {
			continue
		}
		tr = strings.TrimLeft(tr, "#>*•- ")
		tr = strings.ReplaceAll(tr, "**", "")
		tr = strings.ReplaceAll(tr, "__", "")
		tr = strings.ReplaceAll(tr, "`", "")
		tr = strings.TrimSpace(tr)
		if tr == "" {
			continue
		}
		parts = append(parts, tr)
		if len([]rune(strings.Join(parts, " "))) >= maxRunes+20 {
			break
		}
	}
	joined := strings.Join(strings.Fields(strings.Join(parts, " ")), " ")
	return trimPushRunes(joined, maxRunes)
}

func isGenericPushDetail(detail string) bool {
	d := strings.TrimSpace(detail)
	switch d {
	case "", "任务已完成", "已完成", "执行完成", "任务等待审批", "任务执行异常", "本轮执行已完成":
		return true
	}
	return false
}

// FormatScenarioPush builds concise, scenario-tailored title and body text for mobile push notifications
// so every alert clearly identifies which task/review triggered it and what happened.
func FormatScenarioPush(eventType, taskTitle, detail, station string, highRisk bool) (string, string) {
	t := cleanPushSnippet(taskTitle, 26)
	d := cleanPushSnippet(detail, 96)
	st := strings.TrimSpace(station)

	switch eventType {
	case "checkpoint":
		prefix := "等待回复"
		if highRisk {
			prefix = "高风险审批"
		}
		title := "星舵 · " + prefix
		if t != "" {
			title = prefix + " · " + t
		}
		body := d
		if isGenericPushDetail(body) {
			body = "需要你确认后继续执行，点击查看"
		}
		if st != "" {
			body = st + "：" + body
		}
		return title, body

	case "task_done":
		title := "星舵 · 任务待验收"
		if t != "" {
			title = "待验收 · " + t
		}
		var body string
		if !isGenericPushDetail(d) {
			if st != "" {
				body = st + " 已完成：" + d
			} else {
				body = d
			}
		} else if st != "" {
			body = st + " 已完成，点击查看结果并验收"
		} else {
			body = "任务已执行完成，点击查看结果并验收"
		}
		return title, body

	case "task_failed":
		title := "星舵 · 任务执行异常"
		if t != "" {
			title = "执行异常 · " + t
		}
		var body string
		if !isGenericPushDetail(d) {
			if st != "" {
				body = st + " 异常中断：" + d
			} else {
				body = "异常中断：" + d
			}
		} else if st != "" {
			body = st + " 执行异常中断，点击查看原因"
		} else {
			body = "任务执行异常中断，点击查看原因"
		}
		return title, body

	case "code_review":
		title := t
		if title == "" {
			title = "星舵 · 代码评审待确认"
		} else if !strings.Contains(title, "评审") {
			title = "代码评审 · " + title
		}
		body := d
		if body == "" {
			body = "云效 MR 评审已完成，点击查看意见"
		}
		return title, body

	default:
		if t == "" {
			t = "星舵通知"
		}
		return t, d
	}
}

// FormatIncomingTasksPush builds a concise notification for newly arrived live tasks (DingTalk / Yunxiao / Dida).
func FormatIncomingTasksPush(tasks []domain.Task) (targetID, title, body string) {
	if len(tasks) == 0 {
		return "", "", ""
	}
	if len(tasks) == 1 {
		t := tasks[0]
		srcLabel := "新待办"
		switch t.Source {
		case domain.SourceDingTalkDida:
			srcLabel = "钉钉新待办"
		case domain.SourceYunxiao:
			srcLabel = "云效新任务"
		case domain.SourceDida:
			srcLabel = "滴答新待办"
		}
		title = srcLabel
		if cleanT := cleanPushSnippet(t.Title, 24); cleanT != "" {
			title = srcLabel + " · " + cleanT
		}
		var ctxParts []string
		if req := strings.TrimSpace(t.SourceRequester); req != "" {
			ctxParts = append(ctxParts, req)
		}
		if ch := strings.TrimSpace(t.SourceChannel); ch != "" && ch != strings.TrimSpace(t.SourceRequester) {
			ctxParts = append(ctxParts, ch)
		} else if proj := strings.TrimSpace(t.SourceProject); proj != "" && proj != "任务" && proj != "收集箱" {
			ctxParts = append(ctxParts, proj)
		}
		var summary string
		for _, f := range t.Fields {
			if f.Key == "要做" && strings.TrimSpace(f.Value) != "" {
				summary = cleanPushSnippet(f.Value, 76)
				break
			}
		}
		if summary == "" {
			summary = cleanPushSnippet(t.Description, 76)
		}
		prefix := strings.Join(ctxParts, " · ")
		switch {
		case prefix != "" && summary != "":
			body = prefix + "：" + summary
		case prefix != "":
			body = prefix + " 发来新待办，点击查看"
		case summary != "":
			body = summary
		default:
			body = "收到一条新待办，点击查看详情"
		}
		return t.ID, title, body
	}
	title = fmt.Sprintf("收到 %d 条新待办", len(tasks))
	var names []string
	for i, t := range tasks {
		if i >= 3 {
			break
		}
		if cleanT := cleanPushSnippet(t.Title, 18); cleanT != "" {
			names = append(names, "「"+cleanT+"」")
		}
	}
	body = strings.Join(names, "、")
	if len(tasks) > 3 {
		body += fmt.Sprintf(" 等 %d 条", len(tasks))
	}
	if body == "" {
		body = fmt.Sprintf("共收到 %d 条新待办，点击查看", len(tasks))
	}
	return tasks[0].ID, title, body
}

// DispatchPushEvent sends an offline push notification to paired mobile devices when
// a Checkpoint, Task completion/failure, Incoming task, or Code Review awaiting confirmation occurs.
// When distributed sync is enabled, single-source push enforcement ensures only the task's executing
// owner host sends execution pushes and only the intake lease holder (or local creator) sends incoming pushes.
type pushDispatchParams struct {
	EventType         string
	TargetType        string
	TargetID          string
	SyncKey           string
	SpaceID           string
	OriginHostID      string
	OriginHostName    string
	RawTitle          string
	RawBody           string
	AlertID           string
	SkipOwnerCheck    bool
	Silent            bool
	PreloadedSettings *domain.AppSettings
	PreloadedDevices  []domain.PairedMobileDevice
	PreloadedTaskMeta *domain.Task
}

func (m *Manager) spawnPushAsync(fn func()) {
	if m == nil || m.closed.Load() {
		return
	}
	sem := m.pushSem
	if sem != nil {
		select {
		case sem <- struct{}{}:
		default:
			return
		}
	}
	go func() {
		if sem != nil {
			defer func() { <-sem }()
		}
		if m.closed.Load() {
			return
		}
		fn()
	}()
}

// isInQuietHours returns true when now's HH:MM falls inside [startHHMM, endHHMM).
// Supports overnight spans such as "23:00" -> "07:00".
func isInQuietHours(now time.Time, startHHMM, endHHMM string) bool {
	parseHM := func(s string) (int, bool) {
		parts := strings.Split(strings.TrimSpace(s), ":")
		if len(parts) != 2 {
			return 0, false
		}
		h, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
		mi, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err1 != nil || err2 != nil || h < 0 || h > 23 || mi < 0 || mi > 59 {
			return 0, false
		}
		return h*60 + mi, true
	}
	startMin, ok1 := parseHM(startHHMM)
	endMin, ok2 := parseHM(endHHMM)
	if !ok1 || !ok2 || startMin == endMin {
		return false
	}
	curMin := now.Hour()*60 + now.Minute()
	if startMin < endMin {
		return curMin >= startMin && curMin < endMin
	}
	return curMin >= startMin || curMin < endMin
}

// NotifyWidgetRefresh schedules a debounced, rate-limited silent push (`widget_sync`, `Silent: true`)
// to all paired mobile devices with a push token or webhook so home-screen widgets refresh promptly
// without disturbing the user (bypasses DND quiet hours because it produces zero banner/sound).
func (m *Manager) NotifyWidgetRefresh(ctx context.Context, reason string) {
	if m == nil || m.store == nil || m.closed.Load() {
		return
	}
	now := m.nowFn()
	m.widgetPushMu.Lock()
	debounce := m.widgetDebounce
	if debounce <= 0 {
		debounce = 2 * time.Second
	}
	minGap := m.widgetMinGap
	if minGap <= 0 {
		minGap = 5 * time.Second
	}
	delay := debounce
	if !m.widgetPushLastSent.IsZero() {
		if rem := minGap - now.Sub(m.widgetPushLastSent); rem > delay {
			delay = rem
		}
	}
	m.widgetPushPending = true
	m.widgetPushReason = reason
	if m.widgetPushTimer != nil {
		m.widgetPushTimer.Reset(delay)
	} else {
		m.widgetPushTimer = time.AfterFunc(delay, m.flushWidgetRefreshPush)
	}
	m.widgetPushMu.Unlock()
}

func (m *Manager) flushWidgetRefreshPush() {
	if m == nil || m.closed.Load() {
		return
	}
	now := m.nowFn()
	m.widgetPushMu.Lock()
	if !m.widgetPushPending || m.closed.Load() {
		m.widgetPushTimer = nil
		m.widgetPushMu.Unlock()
		return
	}
	minGap := m.widgetMinGap
	if minGap <= 0 {
		minGap = 5 * time.Second
	}
	if !m.widgetPushLastSent.IsZero() && now.Sub(m.widgetPushLastSent) < minGap {
		rem := minGap - now.Sub(m.widgetPushLastSent)
		m.widgetPushTimer = time.AfterFunc(rem, m.flushWidgetRefreshPush)
		m.widgetPushMu.Unlock()
		return
	}
	m.widgetPushPending = false
	m.widgetPushTimer = nil
	m.widgetPushLastSent = now
	m.widgetPushMu.Unlock()

	m.dispatchWidgetRefreshPush(context.Background())
}

func (m *Manager) dispatchWidgetRefreshPush(ctx context.Context) int {
	if m == nil || m.store == nil || m.closed.Load() {
		return 0
	}
	cfg, err := m.store.LoadSettings(ctx)
	if err != nil {
		return 0
	}
	cc := cfg.EffectiveConnectConfig()
	if !cc.Enabled {
		return 0
	}
	devices, err := m.store.ListPairedPeersByRole(ctx, PeerRoleMobile)
	if err != nil || len(devices) == 0 {
		return 0
	}

	spaceID := ""
	if coord := m.getSyncCoordinator(); coord != nil && coord.IsEnabled() {
		spaceID = strings.TrimSpace(coord.SpaceID())
	}
	m.mu.RLock()
	hostID := m.hostID
	hostName := m.hostName
	m.mu.RUnlock()
	if strings.TrimSpace(hostID) == "" {
		hostID = m.SelfHostID(ctx)
	}
	if strings.TrimSpace(hostName) == "" {
		hostName = m.selfHostName(ctx)
	}
	fcmDisp, _ := m.resolveLocalFCMDispatcher(cc)

	sent := 0
	for _, dev := range devices {
		if normalizePeerRole(dev.Role) != PeerRoleMobile {
			continue
		}
		// Silent widget_sync intentionally bypasses DND quiet hours and alert preference toggles.
		req := connectproto.RelayPushDispatchRequest{
			SpaceID:     spaceID,
			HostID:      hostID,
			HostName:    hostName,
			DeviceID:    dev.ID,
			Platform:    dev.Platform,
			PushChannel: dev.PushChannel,
			PushToken:   dev.PushToken,
			WebhookURL:  cc.WebhookPushURL,
			EventType:   "widget_sync",
			TargetType:  "task",
			Silent:      true,
		}
		if strings.TrimSpace(dev.PushToken) != "" {
			sent++
			if strings.EqualFold(dev.PushChannel, "fcm") && fcmDisp != nil && fcmDisp.FCMConfigured() {
				go func(d *relay.PushDispatcher, r connectproto.RelayPushDispatchRequest) {
					pCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					_ = d.Dispatch(pCtx, r)
				}(fcmDisp, req)
			} else {
				data, _ := json.Marshal(req)
				_ = m.sendRelayControl(connectproto.ControlMessage{Type: "push_dispatch", Data: data})
			}
		}
	}
	return sent
}

func (m *Manager) DispatchPushEvent(ctx context.Context, eventType, targetType, targetID, rawTitle, rawBody string) {
	_ = m.dispatchPushEventInternal(ctx, pushDispatchParams{
		EventType:  eventType,
		TargetType: targetType,
		TargetID:   targetID,
		RawTitle:   rawTitle,
		RawBody:    rawBody,
	})
}

func (m *Manager) dispatchPushEventInternal(ctx context.Context, params pushDispatchParams) int {
	if m.store == nil {
		return 0
	}
	eventType := params.EventType
	targetType := params.TargetType
	targetID := params.TargetID
	rawTitle := params.RawTitle
	rawBody := params.RawBody

	var cfg domain.AppSettings
	if params.PreloadedSettings != nil {
		cfg = *params.PreloadedSettings
	} else {
		var err error
		cfg, err = m.store.LoadSettings(ctx)
		if err != nil {
			return 0
		}
	}
	cc := cfg.EffectiveConnectConfig()
	if !cc.Enabled {
		return 0
	}
	// Never send push notifications to desktop_peer records — only to mobile peers!
	devices := params.PreloadedDevices
	if devices == nil {
		var err error
		devices, err = m.store.ListPairedPeersByRole(ctx, PeerRoleMobile)
		if err != nil || len(devices) == 0 {
			return 0
		}
	} else if len(devices) == 0 {
		return 0
	}

	spaceID := strings.TrimSpace(params.SpaceID)
	syncKey := strings.TrimSpace(params.SyncKey)
	taskMeta := params.PreloadedTaskMeta
	if taskMeta != nil && syncKey == "" {
		syncKey = strings.TrimSpace(taskMeta.SyncKey)
	}
	if targetType == "task" && strings.TrimSpace(targetID) != "" {
		if taskMeta == nil {
			if t, tErr := m.store.GetTaskMeta(ctx, targetID); tErr == nil && t != nil {
				taskMeta = t
				if syncKey == "" {
					syncKey = strings.TrimSpace(t.SyncKey)
				}
			}
		}
		if syncKey == "" {
			if sk, sErr := m.store.ResolveSyncKeyByTaskID(ctx, targetID); sErr == nil {
				syncKey = strings.TrimSpace(sk)
			}
		}
	}

	if coord := m.getSyncCoordinator(); coord != nil && coord.IsEnabled() {
		if spaceID == "" {
			spaceID = strings.TrimSpace(coord.SpaceID())
		}
		if !params.SkipOwnerCheck {
			selfHostID := strings.TrimSpace(coord.SelfHostID())
			switch eventType {
			case "checkpoint", "task_done", "task_failed":
				ownerHostID := ""
				if taskMeta != nil {
					ownerHostID = strings.TrimSpace(taskMeta.OwnerHostID)
				}
				if ownerHostID == "" && syncKey != "" {
					if activeRun, rErr := m.store.GetLatestActiveRun(ctx, syncKey, 90*time.Second); rErr == nil && activeRun != nil {
						ownerHostID = strings.TrimSpace(activeRun.OwnerHostID)
					}
				}
				if ownerHostID != "" && selfHostID != "" && !strings.EqualFold(ownerHostID, selfHostID) {
					return 0
				}
			case "task_incoming":
				if taskMeta != nil && taskMeta.Source == domain.SourceLocal {
					localCreator := strings.TrimSpace(taskMeta.OwnerHostID) == "" || strings.EqualFold(strings.TrimSpace(taskMeta.OwnerHostID), selfHostID)
					if !localCreator {
						return 0
					}
				} else {
					leaseName := "worker:dingtalk_intake"
					if taskMeta != nil && taskMeta.Source != "" {
						leaseName = incomingSourceLeaseName(taskMeta.Source)
					}
					if !coord.IsLeaseHeldBySelf(leaseName) {
						return 0
					}
				}
			}
		}
	}

	// Suppress rapid duplicate pushes for the exact same event+target (or alertId) within 15s (skip dedup for manual test pushes).
	if eventType != "test" && (strings.TrimSpace(targetID) != "" || strings.TrimSpace(params.AlertID) != "") {
		dedupKey := eventType + "|" + targetID + "|" + strings.TrimSpace(rawTitle) + "|" + strings.TrimSpace(rawBody)
		if aid := strings.TrimSpace(params.AlertID); aid != "" {
			dedupKey = "alert:" + aid
		}
		now := time.Now()
		if m.nowFn != nil {
			now = m.nowFn()
		}
		m.pushDedupMu.Lock()
		if m.recentPushAt == nil {
			m.recentPushAt = map[string]time.Time{}
		}
		if prev, ok := m.recentPushAt[dedupKey]; ok && now.Sub(prev) < 15*time.Second {
			m.pushDedupMu.Unlock()
			return 0
		}
		if len(m.recentPushAt) > 128 {
			for k, ts := range m.recentPushAt {
				if now.Sub(ts) >= 60*time.Second {
					delete(m.recentPushAt, k)
				}
			}
		}
		m.recentPushAt[dedupKey] = now
		m.pushDedupMu.Unlock()
	}

	fcmDisp, _ := m.resolveLocalFCMDispatcher(cc)

	m.mu.RLock()
	hostID := m.hostID
	hostName := m.hostName
	m.mu.RUnlock()
	if strings.TrimSpace(params.OriginHostID) != "" {
		hostID = strings.TrimSpace(params.OriginHostID)
	}
	if strings.TrimSpace(params.OriginHostName) != "" {
		hostName = strings.TrimSpace(params.OriginHostName)
	}

	title, body := strings.TrimSpace(rawTitle), strings.TrimSpace(rawBody)
	if cc.PrivacyPushMode {
		switch eventType {
		case "test":
			if title == "" {
				title = "星舵 · 测试通知"
			}
			if body == "" {
				body = "电脑端到手机端推送通道已连通"
			}
		case "checkpoint":
			title = "星舵 · 待审批提醒"
			body = "有 1 条任务需要你确认，点击查看详情"
		case "code_review":
			title = "星舵 · 代码评审待确认"
			body = "有 1 条云效 MR 评审已完成，点击查看意见"
		case "task_failed":
			title = "星舵 · 任务执行异常"
			body = "有 1 条任务执行中断，点击查看原因"
		case "task_incoming":
			title = "星舵 · 收到新待办"
			body = "有新待办到达，点击查看详情"
		default:
			title = "星舵 · 任务已完成"
			body = "有 1 条任务等待验收，点击查看结果"
		}
	} else {
		if title == "" {
			title = "星舵通知"
		}
		if body == "" {
			body = "点击查看详情"
		}
	}

	nowLocal := m.nowFn()
	sentCount := 0
	for _, dev := range devices {
		if normalizePeerRole(dev.Role) != PeerRoleMobile {
			continue
		}
		if !params.Silent && eventType != "test" && eventType != "widget_sync" && isInQuietHours(nowLocal, dev.DNDStart, dev.DNDEnd) {
			continue
		}
		if eventType == "checkpoint" && !dev.NotifyCheckpoint {
			continue
		}
		if (eventType == "task_done" || eventType == "task_failed" || eventType == "task_incoming") && !dev.NotifyDone {
			continue
		}
		if eventType == "code_review" && !dev.NotifyCodeReview {
			continue
		}
		req := connectproto.RelayPushDispatchRequest{
			SpaceID:     spaceID,
			HostID:      hostID,
			HostName:    hostName,
			DeviceID:    dev.ID,
			Platform:    dev.Platform,
			PushChannel: dev.PushChannel,
			PushToken:   dev.PushToken,
			WebhookURL:  cc.WebhookPushURL,
			EventType:   eventType,
			TargetType:  targetType,
			TargetID:    targetID,
			SyncKey:     syncKey,
			Title:       title,
			Body:        body,
			Silent:      params.Silent || eventType == "widget_sync",
		}
		if strings.TrimSpace(dev.PushToken) != "" {
			sentCount++
			if strings.EqualFold(dev.PushChannel, "fcm") && fcmDisp != nil && fcmDisp.FCMConfigured() {
				dispCopy := fcmDisp
				reqCopy := req
				m.spawnPushAsync(func() {
					pCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					_ = dispCopy.Dispatch(pCtx, reqCopy)
				})
			} else {
				data, _ := json.Marshal(req)
				_ = m.sendRelayControl(connectproto.ControlMessage{Type: "push_dispatch", Data: data})
			}
		} else if cc.WebhookPushURL != "" && m.webhook != nil {
			sentCount++
			req.PushChannel = "webhook"
			reqCopy := req
			m.spawnPushAsync(func() {
				pCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				defer cancel()
				_ = m.webhook.Dispatch(pCtx, reqCopy)
			})
		}
	}
	return sentCount
}

// TestNotificationResult reports live delivery diagnostics when testing desktop -> mobile notifications.
type TestNotificationResult struct {
	OK                   bool   `json:"ok"`
	OnlineDevices        int    `json:"onlineDevices"`
	PairedDevices        int    `json:"pairedDevices"`
	WSBroadcasted        bool   `json:"wsBroadcasted"`
	PushTokenCount       int    `json:"pushTokenCount"`
	WebhookConfigured    bool   `json:"webhookConfigured"`
	FCMConfigured        bool   `json:"fcmConfigured"`
	FCMDelivered         int    `json:"fcmDelivered"`
	FCMError             string `json:"fcmError,omitempty"`
	OfflinePushAttempted bool   `json:"offlinePushAttempted"`
	Message              string `json:"message"`
}

// SendTestNotification broadcasts a live test notification to online mobile sessions over WebSocket
// and also triggers offline push channels (direct FCM v1 / relay push / webhook) when configured.
func (m *Manager) SendTestNotification(ctx context.Context, title, body string) (TestNotificationResult, error) {
	if m.store == nil {
		return TestNotificationResult{}, errors.New("存储未就绪")
	}
	cfg, err := m.store.LoadSettings(ctx)
	if err != nil {
		return TestNotificationResult{}, err
	}
	cc := cfg.EffectiveConnectConfig()
	if !cc.Enabled {
		return TestNotificationResult{}, errors.New("请先开启 StarHelm 移动连接")
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = "星舵 · 测试通知"
	}
	body = strings.TrimSpace(body)
	if body == "" {
		body = "电脑端到手机端通知弹窗已连通"
	}

	st := m.Status(ctx)
	mobileDevices, _ := m.store.ListPairedPeersByRole(ctx, PeerRoleMobile)
	pairedCount := len(mobileDevices)
	onlineCount := st.OnlineDevices
	pushTokenCount := 0
	for _, dev := range mobileDevices {
		if strings.TrimSpace(dev.PushToken) != "" {
			pushTokenCount++
		}
	}
	webhookConfigured := strings.TrimSpace(cc.WebhookPushURL) != ""
	fcmDisp, _ := m.resolveLocalFCMDispatcher(cc)
	fcmConfigured := fcmDisp != nil && fcmDisp.FCMConfigured()

	wsBroadcasted := false
	if onlineCount > 0 {
		m.BroadcastDesktopEvent("connect:test_notify", map[string]any{
			"title":   title,
			"message": body,
			"sentAt":  m.nowFn().Format(time.RFC3339),
		})
		wsBroadcasted = true
	}

	offlinePushAttempted := false
	fcmDelivered := 0
	var fcmErrMsg string
	if pairedCount > 0 && (pushTokenCount > 0 || webhookConfigured) {
		m.mu.RLock()
		hostID := m.hostID
		hostName := m.hostName
		m.mu.RUnlock()

		for _, dev := range mobileDevices {
			req := connectproto.RelayPushDispatchRequest{
				HostID:      hostID,
				HostName:    hostName,
				DeviceID:    dev.ID,
				Platform:    dev.Platform,
				PushChannel: dev.PushChannel,
				PushToken:   dev.PushToken,
				WebhookURL:  cc.WebhookPushURL,
				EventType:   "test",
				TargetType:  "task",
				TargetID:    "",
				Title:       title,
				Body:        body,
			}
			if strings.TrimSpace(dev.PushToken) != "" {
				offlinePushAttempted = true
				if strings.EqualFold(dev.PushChannel, "fcm") && fcmConfigured {
					pCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
					err := fcmDisp.Dispatch(pCtx, req)
					cancel()
					if err != nil {
						if fcmErrMsg == "" {
							fcmErrMsg = err.Error()
						}
					} else {
						fcmDelivered++
					}
				} else {
					data, _ := json.Marshal(req)
					_ = m.sendRelayControl(connectproto.ControlMessage{Type: "push_dispatch", Data: data})
				}
			} else if webhookConfigured && m.webhook != nil {
				offlinePushAttempted = true
				req.PushChannel = "webhook"
				go func(r connectproto.RelayPushDispatchRequest) {
					pCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
					defer cancel()
					_ = m.webhook.Dispatch(pCtx, r)
				}(req)
			}
		}
	}

	var msg string
	switch {
	case wsBroadcasted && fcmDelivered > 0:
		msg = fmt.Sprintf("已向 %d 台在线手机发送弹窗测试，并通过 FCM 成功推送 %d 台设备", onlineCount, fcmDelivered)
	case wsBroadcasted && fcmErrMsg != "":
		msg = fmt.Sprintf("已向 %d 台在线手机发送弹窗测试，但 FCM 推送失败：%s", onlineCount, fcmErrMsg)
	case wsBroadcasted && offlinePushAttempted:
		msg = fmt.Sprintf("已向 %d 台在线手机发送弹窗测试，并触发离线推送通道", onlineCount)
	case wsBroadcasted:
		msg = fmt.Sprintf("已向 %d 台在线手机发送通知弹窗测试", onlineCount)
	case fcmDelivered > 0:
		msg = fmt.Sprintf("当前无在线手机，已通过 FCM 成功推送 %d 台设备", fcmDelivered)
	case fcmErrMsg != "":
		msg = fmt.Sprintf("FCM 推送失败：%s", fcmErrMsg)
	case offlinePushAttempted:
		msg = "当前无在线手机，已通过离线推送通道发送测试通知"
	case pairedCount == 0:
		msg = "暂无已配对手机，请先扫码配对"
	default:
		msg = "当前没有在线手机，且未配置离线推送（请先在手机打开星舵保持在线，或在下方配置 FCM / Webhook 推送）"
	}

	return TestNotificationResult{
		OK:                   wsBroadcasted || fcmDelivered > 0 || (offlinePushAttempted && fcmErrMsg == ""),
		OnlineDevices:        onlineCount,
		PairedDevices:        pairedCount,
		WSBroadcasted:        wsBroadcasted,
		PushTokenCount:       pushTokenCount,
		WebhookConfigured:    webhookConfigured,
		FCMConfigured:        fcmConfigured,
		FCMDelivered:         fcmDelivered,
		FCMError:             fcmErrMsg,
		OfflinePushAttempted: offlinePushAttempted,
		Message:              msg,
	}, nil
}

func (m *Manager) getIdempotentResp(devicePubKey, action, reqID string) (connectproto.MobileRPCResponse, bool) {
	key := devicePubKey + "|" + action + "|" + reqID
	now := m.nowFn()
	m.mu.Lock()
	defer m.mu.Unlock()
	ent, ok := m.idemp[key]
	if !ok || now.After(ent.expiresAt) {
		delete(m.idemp, key)
		return connectproto.MobileRPCResponse{}, false
	}
	return ent.resp, true
}

func (m *Manager) putIdempotentResp(devicePubKey, action, reqID string, resp connectproto.MobileRPCResponse) {
	raw, err := json.Marshal(resp)
	if err != nil || len(raw) > MaxIdempotencyRespBytes {
		return
	}
	key := devicePubKey + "|" + action + "|" + reqID
	now := m.nowFn()
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.idemp[key]; !exists && len(m.idemp) >= MaxIdempotencyEntries {
		for k, v := range m.idemp {
			if now.After(v.expiresAt) {
				delete(m.idemp, k)
			}
		}
		for len(m.idemp) >= MaxIdempotencyEntries {
			var oldestKey string
			var oldestEnt idempotencyEntry
			first := true
			for k, v := range m.idemp {
				if first || v.createdAt.Before(oldestEnt.createdAt) || (v.createdAt.Equal(oldestEnt.createdAt) && v.seq < oldestEnt.seq) {
					oldestKey = k
					oldestEnt = v
					first = false
				}
			}
			if first {
				break
			}
			delete(m.idemp, oldestKey)
		}
	}
	m.idempSeq++
	m.idemp[key] = idempotencyEntry{
		resp:      resp,
		createdAt: now,
		seq:       m.idempSeq,
		expiresAt: now.Add(IdempotencyTTL),
	}
}

func fallbackName(v, def string) string {
	if s := strings.TrimSpace(v); s != "" {
		return s
	}
	return def
}

func abs64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func writeBridgeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
