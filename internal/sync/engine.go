package sync

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	qrcode "github.com/skip2/go-qrcode"

	"starhelm/internal/buildinfo"
	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

const (
	compactionOpThreshold   = 500
	compactionMaxAge        = 7 * 24 * time.Hour
	opChunkRetentionAge      = 24 * time.Hour
	chunkRetentionAge        = 72 * time.Hour
	tombstoneRetentionAge    = 90 * 24 * time.Hour
	orphanBlobGCInterval     = 24 * time.Hour
	archivalBlobRetentionAge = 7 * 24 * time.Hour
	uploadDebounceWindow    = 1200 * time.Millisecond
	activePollInterval      = 10 * time.Second
	wsConnectedPollInterval = 180 * time.Second
	webdavActivePoll        = 20 * time.Second
	idlePollInterval        = 45 * time.Second
	lockedPollInterval      = 120 * time.Second
	hotSyncPollInterval     = 60 * time.Second
	profilePublishMinGap    = 90 * time.Second
	peerOnlineWindow        = 7 * time.Minute
	groupRefreshMinGap      = 5 * time.Minute
	migrationCheckMinGap         = 10 * time.Minute
	fullHostDiscoverInterval     = 90 * time.Second
	maxOpsPerSnapshotPart        = 1500
	sameKeyEpochLookback         = 32
	maxAttachmentBlobUploadBytes  = 20 * 1024 * 1024
	maxSourceMediaBlobUploadBytes = 20 * 1024 * 1024
	maxTaskBlobUploadBytes        = 10 * 1024 * 1024
	backfillOversizedCooldown     = 1 * time.Hour
	maxUploadedBlobsCache         = 4096
	blobUploadWorkers             = 4
	taskBlobBackfillWorkers       = 4
	maxTaskBlobBackfillPerCycle   = 24
	pullChunkWorkers              = 6
	snapshotUploadWorkers         = 4
	mailboxDeleteWorkers          = 6
	coalescedApplyBatchLimit      = 2000
)

var chunkGzipWriterPool = sync.Pool{
	New: func() any {
		w, err := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		if err != nil {
			return gzip.NewWriter(io.Discard)
		}
		return w
	},
}

// EngineOptions injects desktop dependencies into the distributed Sync Engine.
type EngineOptions struct {
	Store                  *store.Store
	EmitFn                 func(event string, payload any)
	OnMembersChanged       func(ctx context.Context, group domain.SyncSpaceGroup)
	OnHotOpsPush           func(ctx context.Context, ops []domain.SyncOp)
	OnDualRunConflict      func(ctx context.Context, res DualRunResolution)
	OnRemoteChanges        func(ctx context.Context, summary store.RemoteSyncChangeSummary)
	OnRemoteUpdateCommand  func(ctx context.Context, cmd domain.RemoteUpdateCommand)
	LocalRoutesProvider          func() []string
	ConnectEnabledProvider       func() bool
	MobileConnectEnabledProvider func() bool
	HostCapabilitiesProvider     func() (maxConcurrency int, stations []domain.SyncPeerStation)
	MailboxFactory           func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error)
	NowFunc                func() time.Time
}

// OpChunkEnvelope is the compressed JSON payload stored inside hosts/<hostId>/ops/<start>_<end>.enc
// and hosts/<hostId>/snapshots/snap_<hlc>.enc.
type OpChunkEnvelope struct {
	ProtocolMajor int             `json:"protocolMajor"`
	ProtocolMinor int             `json:"protocolMinor"`
	Kind          string          `json:"kind"` // ops | snapshot
	SpaceID       string          `json:"spaceId"`
	Epoch         int             `json:"epoch"`
	HostID        string          `json:"hostId"`
	CreatedAt     time.Time       `json:"createdAt"`
	PartIndex     int             `json:"partIndex,omitempty"`
	TotalParts    int             `json:"totalParts,omitempty"`
	Ops           []domain.SyncOp `json:"ops"`
}

// SyncPairPayload is encoded in starhelm://sync-join?d=<base64url(json)>.
type SyncPairPayload struct {
	V              int               `json:"v"`
	SpaceID        string            `json:"spaceId"`
	SpacePubKey    string            `json:"spacePubKey"`
	RecoveryXPub   string            `json:"recoveryXPub"`
	Epoch          int               `json:"epoch"`
	EpochKeyB64    string            `json:"epochKey"`
	MailboxKind    string            `json:"mailboxKind"`
	RelayURL       string            `json:"relayUrl,omitempty"`
	WebDAVURL      string            `json:"webdavUrl,omitempty"`
	WebDAVUsername string            `json:"webdavUsername,omitempty"`
	WebDAVPassword string            `json:"webdavPassword,omitempty"`
	InviterHostID  string            `json:"inviterHostId"`
	InviterPubKey  string            `json:"inviterPubKey,omitempty"`
	ExpiresAtMs    int64             `json:"expiresAtMs"`
}

var errTransientMailbox = errors.New("sync: transient mailbox error")

func cloneGroupPtr(g *domain.SyncSpaceGroup) *domain.SyncSpaceGroup {
	if g == nil {
		return nil
	}
	cp := *g
	if g.Members != nil {
		cp.Members = append([]domain.SyncGroupMember(nil), g.Members...)
	}
	if g.WrappedEpochKeys != nil {
		cp.WrappedEpochKeys = make(map[string]domain.WrappedEpochKey, len(g.WrappedEpochKeys))
		for k, v := range g.WrappedEpochKeys {
			cp.WrappedEpochKeys[k] = v
		}
	}
	return &cp
}

func validateFetchedGroupAgainstLocal(meta domain.SyncSpaceMeta, localGroup *domain.SyncSpaceGroup, fetched domain.SyncSpaceGroup) error {
	if fetched.SpaceID != meta.SpaceID || fetched.SpacePubKey != meta.SpacePubKey || (meta.RecoveryXPub != "" && fetched.RecoveryXPub != meta.RecoveryXPub) {
		return errors.New("sync: group.json space identity mismatch")
	}
	if localGroup != nil {
		if fetched.Epoch < localGroup.Epoch {
			return fmt.Errorf("sync: group.json epoch rollback (%d < %d)", fetched.Epoch, localGroup.Epoch)
		}
		if fetched.Epoch == localGroup.Epoch {
			if err := VerifyGroupSignature(fetched); err != nil {
				return err
			}
			if localGroup.Signature != "" && fetched.Signature != localGroup.Signature {
				return errors.New("sync: group.json signature diverged at same epoch")
			}
			return nil
		}
		return VerifyGroupTransition(localGroup, fetched)
	}
	// Cold-start fallback when no persisted LastGroup exists: ONLY trust root SpacePubKey authority.
	if fetched.Epoch < meta.GroupEpoch {
		return fmt.Errorf("sync: group.json epoch rollback (%d < %d)", fetched.Epoch, meta.GroupEpoch)
	}
	if err := VerifyGroupSignature(fetched); err != nil {
		return err
	}
	if fetched.SignerPubKey != meta.SpacePubKey {
		return errors.New("sync: untrusted cold-start group.json signer without persisted group state")
	}
	return nil
}

func verifyJoinGroupAuthority(p SyncPairPayload, grp domain.SyncSpaceGroup) error {
	if err := VerifyGroupSignature(grp); err != nil {
		return fmt.Errorf("空间 group.json 签名校验失败: %w", err)
	}
	if grp.SpaceID != p.SpaceID || (p.SpacePubKey != "" && grp.SpacePubKey != p.SpacePubKey) || (p.RecoveryXPub != "" && grp.RecoveryXPub != p.RecoveryXPub) {
		return errors.New("空间 group.json 身份与配对串不匹配")
	}
	if grp.SignerPubKey == p.SpacePubKey {
		return nil
	}
	if p.InviterPubKey != "" && grp.SignerPubKey == p.InviterPubKey {
		return nil
	}
	return errors.New("空间 group.json 签名者未获邀请方或空间根密钥授权")
}

// MailboxMigrationPointer is written to old mailbox as mailbox_migrated.json so peers auto-discover the new mailbox.
type MailboxMigrationPointer struct {
	SpaceID      string    `json:"spaceId"`
	NewKind      string    `json:"newKind"`
	NewURL       string    `json:"newUrl"`
	SignerHostID string    `json:"signerHostId"`
	SignerPubKey string    `json:"signerPubKey"`
	MigratedAt   time.Time `json:"migratedAt"`
	Signature    string    `json:"signature"`
}

// CreateSpaceRequest carries user inputs from UI when initializing a brand new Sync Space.
type CreateSpaceRequest struct {
	MailboxKind    string `json:"mailboxKind"`
	RelayURL       string `json:"relayUrl,omitempty"`
	WebDAVURL      string `json:"webdavUrl,omitempty"`
	WebDAVUsername string `json:"webdavUsername,omitempty"`
	WebDAVPassword string `json:"webdavPassword,omitempty"`
	InviteToken    string `json:"inviteToken,omitempty"`
}

// Engine orchestrates local-first distributed sync, E2EE mailbox I/O, leases, compaction, GC, and handoff.
type Engine struct {
	store             *store.Store
	emitFn            func(event string, payload any)
	onMembersChanged  func(ctx context.Context, group domain.SyncSpaceGroup)
	onHotOpsPush           func(ctx context.Context, ops []domain.SyncOp)
	onDualRunConflict      func(ctx context.Context, res DualRunResolution)
	onRemoteChanges        func(ctx context.Context, summary store.RemoteSyncChangeSummary)
	onRemoteUpdateCommand  func(ctx context.Context, cmd domain.RemoteUpdateCommand)
	localRoutesProvider          func() []string
	connectEnabledProvider       func() bool
	mobileConnectEnabledProvider func() bool
	hostCapabilitiesProvider     func() (maxConcurrency int, stations []domain.SyncPeerStation)
	mailboxFactory           func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error)
	nowFn             func() time.Time

	mu               sync.RWMutex
	enabled          bool
	state            string // disabled | idle | syncing | offline | quota_exceeded | frozen | clone_conflict | upgrade_required | error
	lastError        string
	clockSkewWarning string
	migratedToURL    string
	cloneNotice      *domain.MachineCloneNotice
	hostID           string
	hostName         string
	hostPub          ed25519.PublicKey
	hostPriv         ed25519.PrivateKey
	hostXPriv        *ecdh.PrivateKey

	meta       *domain.SyncSpaceMeta
	group      *domain.SyncSpaceGroup
	groupETag  string
	epochKey   []byte
	subkeys    *EpochSubkeys
	mb         mailbox.SyncMailbox
	leases     *LeaseManager
	clock      *Clock
	cfg        domain.SyncConfig
	peers                  map[string]domain.SyncPeerProfile
	peerProfileETags       map[string]string
	peerProfileHTTPETags   map[string]string
	hostsListETag          string
	peerOpsETag            map[string]string
	peerSnapETag           map[string]string
	pendingWakeHosts       map[string]bool
	pendingWakeSnapshots   map[string]bool
	lastFullHostDiscover   time.Time
	groupJustChanged       bool
	heldLeases             map[string]*LeaseHandle
	remoteLeaseHolders     map[string]cachedRemoteLease
	uploadedBlobs          map[string]bool
	uploadedBlobsSeeded    bool
	uploadedBlobRetryAfter map[string]time.Time
	backfillOversizedSkip  map[string]time.Time
	backfillNegProbe       map[string]int64 // taskID -> updatedAtUnixNano memoized negative probe (nothing to backfill)
	statusCacheMu           sync.Mutex
	statusCacheValid        bool
	statusCacheMutationSeq  uint64
	statusCacheSyncOpsSeq   uint64
	statusCachePendingOps   int
	statusCacheRepoMappings []domain.LocalRepoMapping
	lastHotPushedOpID      string
	blobUploadInFlight       atomic.Bool
	taskBlobBackfillInFlight atomic.Bool
	blobGCInFlight           atomic.Bool
	blobGCMu                 sync.Mutex
	uploadRunning          atomic.Bool
	uploadDirty            atomic.Bool
	syncRunning            atomic.Bool
	syncDirty              atomic.Bool

	lastSyncAt           *time.Time
	lastCompactionAt     time.Time
	lastGCAt             time.Time
	lastProfileAt        time.Time
	lastProfileSig       string
	lastSelfActiveRuns   int
	lastMigrationCheckAt time.Time
	lastGroupCheckAt     time.Time
	groupCheckNeeded     bool
	wsConnected          bool
	opsSinceCompact      int
	chunkSeq             int
	lastChunkMs          uint64
	activityMode         string // active | idle | locked
	hotSyncActive        bool
	selfUpdateState          string
	selfUpdateProgress       int
	selfUpdateTargetVer      string
	selfUpdateError          string
	selfUpdateUpdatedAt      time.Time
	lastSelfUpdPubAt         time.Time
	lastSelfUpdPubState      string
	lastSelfUpdPubProg       int
	lastPeerProfileRefreshAt time.Time

	syncOpMu          sync.Mutex    // structural space mutations (Init / Approve / Revoke / Migrate)
	syncRunMu         sync.Mutex    // full SyncOnce cycle
	uploadMu          sync.Mutex    // independent fast upload path (FlushPendingOps)
	profilePublishSem chan struct{} // 1-buffered lock to serialize profile.enc uploads while respecting ctx cancellation
	remoteUpdateMu    sync.Mutex    // deduplicate concurrent remote update command receipt
	wakeUploadCh  chan struct{}
	wakeSyncCh    chan struct{}
	restartWakeCh chan struct{}
	pollResetCh   chan struct{}
	lifeCtx       context.Context
	lifeCancel    context.CancelFunc
	wsCancel      context.CancelFunc
	workersWG     sync.WaitGroup
	closed        atomic.Bool
}

var _ domain.SyncCoordinator = (*Engine)(nil)

// NewEngine creates a distributed sync Engine bound to store.
func NewEngine(opts EngineOptions) *Engine {
	nowFn := opts.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	e := &Engine{
		store:             opts.Store,
		emitFn:            opts.EmitFn,
		onMembersChanged:  opts.OnMembersChanged,
		onHotOpsPush:           opts.OnHotOpsPush,
		onDualRunConflict:      opts.OnDualRunConflict,
		onRemoteChanges:        opts.OnRemoteChanges,
		onRemoteUpdateCommand:  opts.OnRemoteUpdateCommand,
		localRoutesProvider:          opts.LocalRoutesProvider,
		connectEnabledProvider:       opts.ConnectEnabledProvider,
		mobileConnectEnabledProvider: opts.MobileConnectEnabledProvider,
		hostCapabilitiesProvider:     opts.HostCapabilitiesProvider,
		mailboxFactory:           opts.MailboxFactory,
		nowFn:                  nowFn,
		state:                  "disabled",
		activityMode:           "active",
		peers:                  make(map[string]domain.SyncPeerProfile),
		peerProfileETags:       make(map[string]string),
		peerProfileHTTPETags:   make(map[string]string),
		peerOpsETag:            make(map[string]string),
		peerSnapETag:           make(map[string]string),
		pendingWakeHosts:       make(map[string]bool),
		pendingWakeSnapshots:   make(map[string]bool),
		heldLeases:             make(map[string]*LeaseHandle),
		remoteLeaseHolders:     make(map[string]cachedRemoteLease),
		uploadedBlobs:          make(map[string]bool),
		uploadedBlobRetryAfter: make(map[string]time.Time),
		backfillOversizedSkip:  make(map[string]time.Time),
		backfillNegProbe:       make(map[string]int64),
		profilePublishSem: make(chan struct{}, 1),
		wakeUploadCh:      make(chan struct{}, 1),
		wakeSyncCh:        make(chan struct{}, 1),
		restartWakeCh:     make(chan struct{}, 1),
		pollResetCh:       make(chan struct{}, 1),
		lifeCtx:           lifeCtx,
		lifeCancel:        lifeCancel,
	}
	if e.mailboxFactory == nil {
		e.mailboxFactory = defaultMailboxFactory
	}
	if e.store != nil {
		e.store.SetSyncWriteNotifier(e.NotifyLocalWrite)
	}
	return e
}

func defaultMailboxFactory(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
	switch cfg.MailboxKind {
	case domain.SyncMailboxWebDAV:
		if strings.TrimSpace(cfg.WebDAVURL) == "" {
			return nil, errors.New("WebDAV 地址不能为空")
		}
		return mailbox.NewWebDAVMailbox(cfg.WebDAVURL, spaceID, cfg.WebDAVUsername, cfg.WebDAVPassword), nil
	default:
		u := strings.TrimSpace(cfg.RelayURL)
		if u == "" {
			u = domain.DefaultConnectRelayURL
		}
		return mailbox.NewRelayMailbox(u, spaceID, signerPriv), nil
	}
}

// SetActivityMode adjusts adaptive polling interval ("active" 5s | "idle" 30s | "locked" 120s).
func (e *Engine) SetActivityMode(mode string) {
	e.mu.Lock()
	e.activityMode = mode
	e.mu.Unlock()
}

// SetHotSyncActive lengthens mailbox polling when LAN/Tailscale Connect hot-sync is active.
func (e *Engine) SetHotSyncActive(active bool) {
	e.mu.Lock()
	e.hotSyncActive = active
	e.mu.Unlock()
}

// SetHostCapabilitiesProvider configures a callback returning this host's max concurrency
// and station readiness snapshot to advertise in hosts/<hostId>/profile.enc.
func (e *Engine) SetHostCapabilitiesProvider(fn func() (int, []domain.SyncPeerStation)) {
	e.mu.Lock()
	e.hostCapabilitiesProvider = fn
	e.mu.Unlock()
}

// SetConnectEnabledProvider configures a callback reporting whether this host can accept
// incoming desktop-peer Connect requests (either via full Connect or auto peer-only Relay tunnel).
func (e *Engine) SetConnectEnabledProvider(fn func() bool) {
	e.mu.Lock()
	e.connectEnabledProvider = fn
	e.mu.Unlock()
}

// SetMobileConnectEnabledProvider configures a callback reporting whether this host accepts
// direct mobile app Connect sessions (true only when full Mobile Connect is enabled, false in peerRelayOnly mode).
func (e *Engine) SetMobileConnectEnabledProvider(fn func() bool) {
	e.mu.Lock()
	e.mobileConnectEnabledProvider = fn
	e.mu.Unlock()
}

func (e *Engine) IsEnabled() bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.enabled && e.meta != nil && e.cloneNotice == nil
}

func (e *Engine) SelfHostID() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.hostID
}

func (e *Engine) SelfHostName() string {
	e.mu.RLock()
	hid := e.hostID
	hn := e.hostName
	e.mu.RUnlock()
	if hid != "" {
		if alias := resolveMemberAlias(e.effectiveMemberAliases(context.Background()), hid); alias != "" {
			return alias
		}
	}
	return hn
}

func (e *Engine) SpaceID() string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.meta == nil {
		return ""
	}
	return e.meta.SpaceID
}

func (e *Engine) CurrentGroup() *domain.SyncSpaceGroup {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.group == nil {
		return nil
	}
	cp := *e.group
	return &cp
}

func (e *Engine) ensureHostIdentity(ctx context.Context) error {
	ident, err := e.store.GetConnectHostIdentity(ctx)
	if err != nil {
		return err
	}
	if ident == nil || ident.PrivKeyB64 == "" {
		pub, priv, gErr := connectproto.GenerateEd25519Keypair()
		if gErr != nil {
			return gErr
		}
		ident = &domain.ConnectHostIdentity{
			HostID:     connectproto.DeriveHostID(pub),
			PubKeyB64:  connectproto.EncodeB64(pub),
			PrivKeyB64: connectproto.EncodeB64(priv),
			CreatedAt:  e.nowFn().UTC(),
		}
		if err := e.store.SaveConnectHostIdentity(ctx, *ident); err != nil {
			return err
		}
	}
	pubB, err := connectproto.DecodeB64(ident.PubKeyB64)
	if err != nil || len(pubB) != ed25519.PublicKeySize {
		return errors.New("sync: invalid persisted host pubkey")
	}
	privB, err := connectproto.DecodeB64(ident.PrivKeyB64)
	if err != nil || len(privB) != ed25519.PrivateKeySize {
		return errors.New("sync: invalid persisted host privkey")
	}
	xPriv, err := DeriveDeviceX25519Key(ed25519.PrivateKey(privB))
	if err != nil {
		return err
	}
	hn, _ := os.Hostname()
	if cfg, cErr := e.store.LoadSettings(ctx); cErr == nil && cfg.Connect != nil && strings.TrimSpace(cfg.Connect.HostName) != "" {
		hn = strings.TrimSpace(cfg.Connect.HostName)
	}
	if hn == "" {
		hn = ident.HostID
	}
	e.mu.Lock()
	prevHostID := e.hostID
	e.hostID = ident.HostID
	e.hostName = hn
	e.hostPub = ed25519.PublicKey(pubB)
	e.hostPriv = ed25519.PrivateKey(privB)
	e.hostXPriv = xPriv
	if e.clock == nil || prevHostID != ident.HostID {
		e.clock = NewClock(ident.HostID, e.nowFn)
		e.clock.SetDriftWarningHandler(func(msg string) {
			e.mu.Lock()
			e.clockSkewWarning = msg
			e.mu.Unlock()
			e.emitStatus(context.Background())
		})
	}
	e.mu.Unlock()
	return nil
}

func (e *Engine) newLeaseManager(mb mailbox.SyncMailbox, spaceID string, epoch int, hostID, hostName string, sub *EpochSubkeys, clk *Clock) *LeaseManager {
	lm := NewLeaseManager(mb, spaceID, epoch, hostID, hostName, sub, clk)
	if e != nil && e.nowFn != nil {
		lm.SetNowFunc(e.nowFn)
	}
	return lm
}

func (e *Engine) lifecycleCtx() context.Context {
	if e == nil {
		return context.Background()
	}
	e.mu.RLock()
	ctx := e.lifeCtx
	e.mu.RUnlock()
	if ctx != nil {
		return ctx
	}
	if e.closed.Load() {
		c, cancel := context.WithCancel(context.Background())
		cancel()
		return c
	}
	return context.Background()
}

func closeMailbox(mb mailbox.SyncMailbox) {
	if closer, ok := mb.(io.Closer); ok && closer != nil {
		_ = closer.Close()
	}
}

// Close stops background sync workers, cancels lifecycle contexts, closes mailbox transport idle conns,
// and cancels any active Wake WebSocket.
func (e *Engine) Close() {
	if e == nil {
		return
	}
	e.closed.Store(true)
	e.mu.Lock()
	wsCancel := e.wsCancel
	e.wsCancel = nil
	lifeCancel := e.lifeCancel
	mb := e.mb
	e.mu.Unlock()
	if wsCancel != nil {
		wsCancel()
	}
	if lifeCancel != nil {
		lifeCancel()
	}
	closeMailbox(mb)
}

// Init loads persisted sync space metadata, checks for portable-directory machine clones,
// and activates the store OpLog recorder if sync is enabled.
func (e *Engine) Init(ctx context.Context) error {
	e.syncOpMu.Lock()
	defer e.syncOpMu.Unlock()
	e.syncRunMu.Lock()
	defer e.syncRunMu.Unlock()
	e.uploadMu.Lock()
	defer e.uploadMu.Unlock()
	return e.initLocked(ctx)
}

func (e *Engine) initLocked(ctx context.Context) error {
	if err := e.ensureHostIdentity(ctx); err != nil {
		return err
	}
	cfg, err := e.store.LoadSettings(ctx)
	if err != nil {
		return err
	}
	sc := cfg.EffectiveSyncConfig()
	meta, err := e.store.GetSyncSpaceMeta(ctx)
	if err != nil {
		return err
	}

	e.mu.Lock()
	e.cfg = sc
	e.meta = meta
	e.resetHostListCachesLocked()
	e.peerProfileHTTPETags = make(map[string]string)
	e.uploadedBlobsSeeded = false
	e.uploadedBlobRetryAfter = make(map[string]time.Time)
	e.lastHotPushedOpID = ""
	e.enabled = sc.Enabled && meta != nil && meta.SpaceID != ""
	if !e.enabled {
		prevMB := e.mb
		e.mb = nil
		e.state = "disabled"
		e.group = nil
		e.mu.Unlock()
		closeMailbox(prevMB)
		e.store.SetSyncRecorder("", nil)
		e.notifyRestartWake()
		return nil
	}

	// Portable / copied Data directory clone guard (§7.1).
	actualMachine := MachineGUIDHash()
	if meta.MachineGUIDHash != "" && meta.MachineGUIDHash != actualMachine {
		e.cloneNotice = &domain.MachineCloneNotice{
			ExpectedHash: meta.MachineGUIDHash,
			ActualHash:   actualMachine,
			OldHostID:    meta.HostID,
			SpaceID:      meta.SpaceID,
		}
		e.state = "clone_conflict"
		e.mu.Unlock()
		e.store.SetSyncRecorder("", nil)
		return nil
	}
	e.cloneNotice = nil

	ek, err := connectproto.DecodeB64(meta.EpochKeyB64)
	if err != nil || len(ek) != 32 {
		e.state = "error"
		e.lastError = "本地同步主密钥缺失或损坏，请使用 24 词恢复口令重新恢复"
		e.mu.Unlock()
		return nil
	}
	sub, err := DeriveEpochSubkeys(ek, meta.SpaceID, meta.GroupEpoch)
	if err != nil {
		e.mu.Unlock()
		return err
	}
	mb, err := e.mailboxFactory(sc, meta.SpaceID, e.hostPriv)
	if err != nil {
		e.state = "error"
		e.lastError = err.Error()
		e.mu.Unlock()
		return nil
	}
	e.epochKey = ek
	e.subkeys = sub
	prevMB := e.mb
	e.mb = mb
	if meta.LastGroup != nil &&
		meta.LastGroup.SpaceID == meta.SpaceID &&
		meta.LastGroup.SpacePubKey == meta.SpacePubKey &&
		VerifyGroupSignature(*meta.LastGroup) == nil {
		e.group = cloneGroupPtr(meta.LastGroup)
	}
	if meta.LastGCAt != nil && !meta.LastGCAt.IsZero() {
		e.lastGCAt = *meta.LastGCAt
	}
	if meta.LastCompactionAt != nil && !meta.LastCompactionAt.IsZero() {
		e.lastCompactionAt = *meta.LastCompactionAt
	} else if !meta.UpdatedAt.IsZero() {
		e.lastCompactionAt = meta.UpdatedAt.UTC()
	} else {
		e.lastCompactionAt = e.nowFn().UTC()
	}
	e.leases = e.newLeaseManager(mb, meta.SpaceID, meta.GroupEpoch, e.hostID, e.hostName, sub, e.clock)
	e.state = "idle"
	hostID := e.hostID
	clk := e.clock
	e.mu.Unlock()
	if prevMB != mb {
		closeMailbox(prevMB)
	}

	e.store.SetSyncCredentialsEnabled(sc.SyncCredentials)
	e.store.SetSyncRecorder(hostID, clk.Next)
	e.notifyRestartWake()
	return nil
}

// ReloadOptions updates lightweight sync option flags without blocking on SyncOnce or resetting mailbox connections.
func (e *Engine) ReloadOptions(ctx context.Context) error {
	cfg, err := e.store.LoadSettings(ctx)
	if err != nil {
		return err
	}
	sc := cfg.EffectiveSyncConfig()
	e.mu.Lock()
	prev := e.cfg
	e.cfg = sc
	needReinit := prev.Enabled != sc.Enabled ||
		prev.MailboxKind != sc.MailboxKind ||
		prev.RelayURL != sc.RelayURL ||
		prev.WebDAVURL != sc.WebDAVURL ||
		prev.WebDAVUsername != sc.WebDAVUsername ||
		prev.WebDAVPassword != sc.WebDAVPassword
	var metaToSave *domain.SyncSpaceMeta
	if e.meta != nil && e.meta.SyncCredentials != sc.SyncCredentials {
		e.meta.SyncCredentials = sc.SyncCredentials
		e.meta.UpdatedAt = e.nowFn().UTC()
		cp := *e.meta
		metaToSave = &cp
	}
	e.mu.Unlock()
	if metaToSave != nil {
		_ = e.store.SaveSyncSpaceMeta(ctx, *metaToSave)
	}
	e.store.SetSyncCredentialsEnabled(sc.SyncCredentials)
	if needReinit {
		return e.Init(ctx)
	}
	return nil
}

// GetJoinIdentity returns this desktop's public join descriptor & compact requestCode so an existing desktop_admin
// can approve this host into group.json before it previews or joins a Sync Space.
func (e *Engine) GetJoinIdentity(ctx context.Context) (*domain.SyncJoinIdentity, error) {
	if err := e.ensureHostIdentity(ctx); err != nil {
		return nil, err
	}
	e.mu.RLock()
	id := domain.SyncJoinIdentity{
		HostID:       e.hostID,
		HostName:     e.hostName,
		Role:         domain.SyncRoleDesktopAdmin,
		PubKey:       connectproto.EncodeB64(e.hostPub),
		X25519PubKey: connectproto.EncodeB64(e.hostXPriv.PublicKey().Bytes()),
	}
	e.mu.RUnlock()
	raw, err := json.Marshal(id)
	if err != nil {
		return nil, err
	}
	id.RequestCode = "starhelm://sync-req?d=" + connectproto.EncodeB64(raw)
	return &id, nil
}

// ParseSyncJoinRequest decodes a starhelm://sync-req?d=... join identity code into a SyncGroupMember.
func ParseSyncJoinRequest(code string) (domain.SyncGroupMember, error) {
	s := strings.TrimSpace(code)
	const prefix = "starhelm://sync-req?d="
	if strings.HasPrefix(s, prefix) {
		s = strings.TrimPrefix(s, prefix)
	}
	raw, err := connectproto.DecodeB64(s)
	if err != nil {
		return domain.SyncGroupMember{}, fmt.Errorf("无效的入组身份码: %w", err)
	}
	var id domain.SyncJoinIdentity
	if err := json.Unmarshal(raw, &id); err != nil {
		return domain.SyncGroupMember{}, fmt.Errorf("解析入组身份码失败: %w", err)
	}
	if strings.TrimSpace(id.HostID) == "" || strings.TrimSpace(id.PubKey) == "" || strings.TrimSpace(id.X25519PubKey) == "" {
		return domain.SyncGroupMember{}, errors.New("入组身份码缺少主机公钥信息")
	}
	pubB, err := connectproto.DecodeB64(id.PubKey)
	if err != nil || len(pubB) != ed25519.PublicKeySize {
		return domain.SyncGroupMember{}, errors.New("入组身份码 Ed25519 公钥无效")
	}
	if connectproto.DeriveHostID(ed25519.PublicKey(pubB)) != id.HostID {
		return domain.SyncGroupMember{}, errors.New("入组身份码 HostID 与公钥不匹配")
	}
	xPubB, err := connectproto.DecodeB64(id.X25519PubKey)
	if err != nil || len(xPubB) != 32 {
		return domain.SyncGroupMember{}, errors.New("入组身份码 X25519 密钥封装公钥无效")
	}
	if _, err := ecdh.X25519().NewPublicKey(xPubB); err != nil {
		return domain.SyncGroupMember{}, errors.New("入组身份码 X25519 公钥格式非法")
	}
	role := id.Role
	if role != domain.SyncRoleDesktopAdmin && role != domain.SyncRoleMobileClient {
		role = domain.SyncRoleDesktopAdmin
	}
	return domain.SyncGroupMember{
		HostID:       id.HostID,
		HostName:     strings.TrimSpace(id.HostName),
		Role:         role,
		PubKey:       id.PubKey,
		X25519PubKey: id.X25519PubKey,
	}, nil
}

// ResolveMachineClone handles a detected portable-directory copy:
// mode == "reinstall" keeps existing hostId and updates machineGuidHash;
// mode == "new_host" mints a fresh hostId/Ed25519 identity and clears space binding so user can rejoin cleanly.
func (e *Engine) ResolveMachineClone(ctx context.Context, mode string) (*domain.SyncStatus, error) {
	e.syncOpMu.Lock()
	defer e.syncOpMu.Unlock()
	e.syncRunMu.Lock()
	defer e.syncRunMu.Unlock()
	e.uploadMu.Lock()
	defer e.uploadMu.Unlock()

	meta, err := e.store.GetSyncSpaceMeta(ctx)
	if err != nil || meta == nil {
		return e.Status(ctx), errors.New("未找到空间绑定信息")
	}
	switch mode {
	case "reinstall":
		meta.MachineGUIDHash = MachineGUIDHash()
		meta.UpdatedAt = e.nowFn().UTC()
		if err := e.store.SaveSyncSpaceMeta(ctx, *meta); err != nil {
			return nil, err
		}
		if err := e.initLocked(ctx); err != nil {
			return nil, err
		}
	case "new_host":
		pub, priv, err := connectproto.GenerateEd25519Keypair()
		if err != nil {
			return nil, err
		}
		if err := e.store.SaveConnectHostIdentity(ctx, domain.ConnectHostIdentity{
			HostID:     connectproto.DeriveHostID(pub),
			PubKeyB64:  connectproto.EncodeB64(pub),
			PrivKeyB64: connectproto.EncodeB64(priv),
			CreatedAt:  e.nowFn().UTC(),
		}); err != nil {
			return nil, err
		}
		if err := e.store.DeleteSyncSpaceMeta(ctx); err != nil {
			return nil, err
		}
		if _, err := e.store.UpdateSettings(ctx, func(s *domain.AppSettings) error {
			sc := s.EffectiveSyncConfig()
			sc.Enabled = false
			s.Sync = &sc
			return nil
		}); err != nil {
			return nil, err
		}
		e.mu.Lock()
		prevMB := e.mb
		e.cloneNotice = nil
		e.meta = nil
		e.group = nil
		e.groupETag = ""
		e.mb = nil
		e.epochKey = nil
		e.subkeys = nil
		e.leases = nil
		e.clock = nil
		e.lastError = ""
		e.cfg.Enabled = false
		e.enabled = false
		e.state = "disabled"
		e.mu.Unlock()
		closeMailbox(prevMB)
		e.store.SetSyncRecorder("", nil)
		_ = e.ensureHostIdentity(ctx)
	default:
		return nil, fmt.Errorf("unknown clone resolution mode %q", mode)
	}
	e.emitStatus(ctx)
	e.notifyRestartWake()
	return e.Status(ctx), nil
}

// CreateSpace initializes a brand-new Sync Space, uploads the signed group.json & historical baseline snapshot,
// and returns the 24-word disaster recovery phrase (never persisted on disk).
func (e *Engine) CreateSpace(ctx context.Context, req CreateSpaceRequest) (recoveryPhrase string, st *domain.SyncStatus, err error) {
	e.syncOpMu.Lock()
	defer e.syncOpMu.Unlock()
	e.syncRunMu.Lock()
	defer e.syncRunMu.Unlock()
	e.uploadMu.Lock()
	defer e.uploadMu.Unlock()

	if err := e.ensureHostIdentity(ctx); err != nil {
		return "", nil, err
	}
	// Persist mailbox config into settings first.
	cfg, err := e.store.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		sc := s.EffectiveSyncConfig()
		sc.Enabled = true
		if req.MailboxKind != "" {
			sc.MailboxKind = req.MailboxKind
		}
		if req.RelayURL != "" {
			sc.RelayURL = strings.TrimRight(strings.TrimSpace(req.RelayURL), "/")
		}
		if req.WebDAVURL != "" {
			sc.WebDAVURL = strings.TrimRight(strings.TrimSpace(req.WebDAVURL), "/")
		}
		if req.WebDAVUsername != "" {
			sc.WebDAVUsername = req.WebDAVUsername
		}
		if req.WebDAVPassword != "" {
			sc.WebDAVPassword = req.WebDAVPassword
		}
		s.Sync = &sc
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	sc := cfg.EffectiveSyncConfig()

	seed, err := GenerateRootSeed()
	if err != nil {
		return "", nil, err
	}
	phrase, err := EncodeMnemonic(seed)
	if err != nil {
		return "", nil, err
	}
	root, err := DeriveSpaceRootKeys(seed)
	if err != nil {
		return "", nil, err
	}
	epochKey, err := GenerateEpochMasterKey()
	if err != nil {
		return "", nil, err
	}

	e.mu.RLock()
	hostID, hostName := e.hostID, e.hostName
	hostPub, hostPriv, hostXPriv := e.hostPub, e.hostPriv, e.hostXPriv
	e.mu.RUnlock()

	wSelf, err := WrapEpochKey(epochKey, hostXPriv.PublicKey().Bytes(), root.SpaceID, 1)
	if err != nil {
		return "", nil, err
	}
	wRec, err := WrapEpochKey(epochKey, root.RecoveryXPub.Bytes(), root.SpaceID, 1)
	if err != nil {
		return "", nil, err
	}

	group := domain.SyncSpaceGroup{
		ProtocolMajor: domain.SyncProtocolMajor,
		ProtocolMinor: domain.SyncProtocolMinor,
		SpaceID:       root.SpaceID,
		SpacePubKey:   connectproto.EncodeB64(root.SpaceSignPub),
		RecoveryXPub:  connectproto.EncodeB64(root.RecoveryXPub.Bytes()),
		Epoch:         1,
		Members: []domain.SyncGroupMember{
			{
				HostID:       hostID,
				HostName:     hostName,
				Role:         domain.SyncRoleDesktopAdmin,
				PubKey:       connectproto.EncodeB64(hostPub),
				X25519PubKey: connectproto.EncodeB64(hostXPriv.PublicKey().Bytes()),
				AddedAt:      e.nowFn().UTC(),
				AddedBy:      "root",
			},
		},
		WrappedEpochKeys: map[string]domain.WrappedEpochKey{
			hostID:     wSelf,
			"recovery": wRec,
		},
	}
	if err := SignGroup(&group, "root", root.SpaceSignPriv); err != nil {
		return "", nil, err
	}

	mb, err := e.mailboxFactory(sc, root.SpaceID, hostPriv)
	if err != nil {
		return "", nil, err
	}
	installedMB := false
	defer func() {
		if !installedMB {
			closeMailbox(mb)
		}
	}()
	var groupETag string
	if rm, ok := mb.(*mailbox.RelayMailbox); ok {
		groupETag, _, err = rm.InitSpace(ctx, group, req.InviteToken)
		if err != nil {
			return "", nil, err
		}
	} else {
		gBytes, _ := json.Marshal(group)
		groupETag, err = mb.PutIfMatch(ctx, "group.json", gBytes, "")
		if err != nil {
			return "", nil, err
		}
	}

	sub, err := DeriveEpochSubkeys(epochKey, root.SpaceID, 1)
	if err != nil {
		return "", nil, err
	}

	now := e.nowFn().UTC()
	lastCompact := now
	meta := domain.SyncSpaceMeta{
		SpaceID:          root.SpaceID,
		SpacePubKey:      group.SpacePubKey,
		RecoveryXPub:     group.RecoveryXPub,
		GroupEpoch:       1,
		MailboxKind:      sc.MailboxKind,
		SyncCredentials:  sc.SyncCredentials,
		MachineGUIDHash:  MachineGUIDHash(),
		HostID:           hostID,
		HostName:         hostName,
		EpochKeyB64:      connectproto.EncodeB64(epochKey),
		LastGroup:        cloneGroupPtr(&group),
		LastCompactionAt: &lastCompact,
		UpdatedAt:        now,
	}
	if err := e.store.SaveSyncSpaceMeta(ctx, meta); err != nil {
		return "", nil, err
	}

	e.mu.Lock()
	prevMB := e.mb
	e.cfg = sc
	e.meta = &meta
	e.group = &group
	e.groupETag = groupETag
	e.epochKey = epochKey
	e.subkeys = sub
	e.mb = mb
	installedMB = true
	e.leases = e.newLeaseManager(mb, root.SpaceID, 1, hostID, hostName, sub, e.clock)
	e.lastCompactionAt = now
	e.resetHostListCachesLocked()
	e.peerProfileHTTPETags = make(map[string]string)
	e.uploadedBlobs = make(map[string]bool)
	e.uploadedBlobsSeeded = false
	e.uploadedBlobRetryAfter = make(map[string]time.Time)
	e.lastHotPushedOpID = ""
	e.enabled = true
	e.state = "idle"
	e.lastError = ""
	e.mu.Unlock()
	if prevMB != mb {
		closeMailbox(prevMB)
	}

	e.store.SetSyncCredentialsEnabled(sc.SyncCredentials)
	e.store.SetSyncRecorder(hostID, e.clock.Next)

	// Export existing historical data using real updated_at HLCs as initial baseline snapshot.
	baselineOps, err := e.store.ExportBaselineOps(ctx, hostID, sc.AttachmentMaxAgeDay)
	if err == nil && len(baselineOps) > 0 {
		_ = e.uploadSnapshot(ctx, baselineOps, false)
	}
	_ = e.publishProfile(ctx)
	e.emitMembersChanged(ctx)
	e.emitStatus(ctx)
	e.notifyRestartWake()
	return phrase, e.Status(ctx), nil
}

// StartPairing generates an ephemeral pairing URI + QR code for adding another desktop to this Sync Space.
func (e *Engine) StartPairing(ctx context.Context) (*domain.SyncPairingSession, error) {
	e.mu.RLock()
	if !e.enabled || e.meta == nil || len(e.epochKey) != 32 {
		e.mu.RUnlock()
		return nil, errors.New("请先创建或加入同步空间")
	}
	payload := SyncPairPayload{
		V:              1,
		SpaceID:        e.meta.SpaceID,
		SpacePubKey:    e.meta.SpacePubKey,
		RecoveryXPub:   e.meta.RecoveryXPub,
		Epoch:          e.meta.GroupEpoch,
		EpochKeyB64:    connectproto.EncodeB64(e.epochKey),
		MailboxKind:    e.cfg.MailboxKind,
		RelayURL:       e.cfg.RelayURL,
		WebDAVURL:      e.cfg.WebDAVURL,
		WebDAVUsername: e.cfg.WebDAVUsername,
		WebDAVPassword: e.cfg.WebDAVPassword,
		InviterHostID:  e.hostID,
		InviterPubKey:  connectproto.EncodeB64(e.hostPub),
		ExpiresAtMs:    e.nowFn().Add(5 * time.Minute).UnixMilli(),
	}
	spaceID := e.meta.SpaceID
	hostID := e.hostID
	e.mu.RUnlock()

	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	uri := "starhelm://sync-join?d=" + connectproto.EncodeB64(raw)
	qrDataURL := ""
	if png, qErr := qrcode.Encode(uri, qrcode.Medium, 220); qErr == nil {
		qrDataURL = "data:image/png;base64," + base64.StdEncoding.EncodeToString(png)
	}
	return &domain.SyncPairingSession{
		PairURI:   uri,
		QRDataURL: qrDataURL,
		SpaceID:   spaceID,
		HostID:    hostID,
		ExpiresAt: time.UnixMilli(payload.ExpiresAtMs).UTC(),
	}, nil
}

// ParseSyncPairURI decodes a starhelm://sync-join?d=... URI.
func ParseSyncPairURI(uri string) (SyncPairPayload, error) {
	s := strings.TrimSpace(uri)
	const prefix = "starhelm://sync-join?d="
	if strings.HasPrefix(s, prefix) {
		s = strings.TrimPrefix(s, prefix)
	}
	raw, err := connectproto.DecodeB64(s)
	if err != nil {
		return SyncPairPayload{}, fmt.Errorf("无效的同步配对串: %w", err)
	}
	var p SyncPairPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return SyncPairPayload{}, fmt.Errorf("解析同步配对串失败: %w", err)
	}
	if p.SpaceID == "" || p.EpochKeyB64 == "" {
		return SyncPairPayload{}, errors.New("配对串缺少空间信息")
	}
	return p, nil
}

// ApproveJoinMember is invoked on an existing desktop_admin host to add a new member (desktop_admin or mobile_client)
// to group.json by signing a new epoch with CAS (strictly complying with Relay edge authorization).
func (e *Engine) ApproveJoinMember(ctx context.Context, member domain.SyncGroupMember) (*domain.SyncSpaceGroup, error) {
	e.syncOpMu.Lock()
	defer e.syncOpMu.Unlock()
	e.syncRunMu.Lock()
	defer e.syncRunMu.Unlock()
	e.uploadMu.Lock()
	defer e.uploadMu.Unlock()

	e.mu.RLock()
	if !e.enabled || e.mb == nil || e.meta == nil || len(e.epochKey) != 32 {
		e.mu.RUnlock()
		return nil, errors.New("同步未启用")
	}
	mb := e.mb
	hostID := e.hostID
	hostPriv := e.hostPriv
	metaCopy := *e.meta
	localGrp := cloneGroupPtr(e.group)
	spaceID := metaCopy.SpaceID
	attachDays := e.cfg.AttachmentMaxAgeDay
	epochKey := append([]byte(nil), e.epochKey...)
	e.mu.RUnlock()

	cur, curETag, err := e.fetchGroupFrom(ctx, mb)
	if err != nil {
		return nil, err
	}
	if err := validateFetchedGroupAgainstLocal(metaCopy, localGrp, *cur); err != nil {
		return nil, err
	}
	next := *cur
	next.Epoch = cur.Epoch + 1
	next.Members = append([]domain.SyncGroupMember(nil), cur.Members...)
	if member.Role == "" {
		member.Role = domain.SyncRoleDesktopAdmin
	}
	if member.AddedAt.IsZero() {
		member.AddedAt = e.nowFn().UTC()
	}
	member.AddedBy = hostID
	found := false
	for i := range next.Members {
		if next.Members[i].HostID == member.HostID {
			next.Members[i] = member
			found = true
			break
		}
	}
	if !found {
		next.Members = append(next.Members, member)
	}
	next.WrappedEpochKeys = make(map[string]domain.WrappedEpochKey, len(cur.WrappedEpochKeys)+1)
	for k, v := range cur.WrappedEpochKeys {
		next.WrappedEpochKeys[k] = v
	}
	// Wrap current epochKey for every member that has X25519PubKey + recovery key under next.Epoch so AAD matches next.Epoch.
	// Note: adding a member keeps the same epochKey; only revocation rotates epochKey.
	// Re-wrap all keys under next.Epoch for clean epoch-bound key wrapping.
	for _, m := range next.Members {
		if m.X25519PubKey != "" {
			xPub, dErr := connectproto.DecodeB64(m.X25519PubKey)
			if dErr != nil {
				return nil, fmt.Errorf("sync: invalid member %s x25519 key: %w", m.HostID, dErr)
			}
			w, wErr := WrapEpochKey(epochKey, xPub, spaceID, next.Epoch)
			if wErr != nil {
				return nil, fmt.Errorf("sync: wrap epoch key for member %s: %w", m.HostID, wErr)
			}
			next.WrappedEpochKeys[m.HostID] = w
		}
	}
	if next.RecoveryXPub != "" {
		recPub, dErr := connectproto.DecodeB64(next.RecoveryXPub)
		if dErr != nil {
			return nil, fmt.Errorf("sync: invalid recovery x25519 key: %w", dErr)
		}
		w, wErr := WrapEpochKey(epochKey, recPub, spaceID, next.Epoch)
		if wErr != nil {
			return nil, fmt.Errorf("sync: wrap epoch key for recovery: %w", wErr)
		}
		next.WrappedEpochKeys["recovery"] = w
	}
	if err := SignGroup(&next, hostID, hostPriv); err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(next)
	newETag, err := mb.PutIfMatch(ctx, "group.json", raw, curETag)
	if err != nil {
		return nil, err
	}

	// Update local epoch & subkeys cleanly.
	sub, err := DeriveEpochSubkeys(epochKey, spaceID, next.Epoch)
	if err != nil {
		return nil, err
	}
	var metaToSave *domain.SyncSpaceMeta
	e.mu.Lock()
	e.group = &next
	e.groupETag = newETag
	e.subkeys = sub
	e.resetHostListCachesLocked()
	if e.meta != nil {
		e.meta.GroupEpoch = next.Epoch
		e.meta.LastGroup = cloneGroupPtr(&next)
		e.meta.UpdatedAt = e.nowFn().UTC()
		cp := *e.meta
		metaToSave = &cp
	}
	newLM := e.newLeaseManager(mb, spaceID, next.Epoch, e.hostID, e.hostName, sub, e.clock)
	e.leases = newLM
	e.mu.Unlock()
	if metaToSave != nil {
		_ = e.store.SaveSyncSpaceMeta(ctx, *metaToSave)
	}
	// Preserve active leases seamlessly across same-key epoch bump (LeasePathKey is epoch-independent).
	e.migrateHeldLeases(ctx, newLM, false, mb)

	// Publish a fresh snapshot under next.Epoch so joining desktops and P3 mobile clients can immediately read at currentEpoch.
	if snapOps, sErr := e.store.ExportBaselineOps(ctx, hostID, attachDays); sErr == nil && len(snapOps) > 0 {
		_ = e.uploadSnapshot(ctx, snapOps, false)
	}
	_ = e.publishProfile(ctx)

	e.emitMembersChanged(ctx)
	e.emitStatus(ctx)
	return &next, nil
}

// PreviewJoinSpace downloads remote snapshots/ops from a paired space into memory and runs a read-only DryRunMergePreview.
func (e *Engine) PreviewJoinSpace(ctx context.Context, pairURI string) (domain.SyncDryRunPreview, error) {
	if err := e.ensureHostIdentity(ctx); err != nil {
		return domain.SyncDryRunPreview{}, err
	}
	p, err := ParseSyncPairURI(pairURI)
	if err != nil {
		return domain.SyncDryRunPreview{}, err
	}
	if p.ExpiresAtMs <= 0 || e.nowFn().UTC().UnixMilli() > p.ExpiresAtMs {
		return domain.SyncDryRunPreview{}, errors.New("同步配对串已过期，请重新生成配对码")
	}
	ek, err := connectproto.DecodeB64(p.EpochKeyB64)
	if err != nil || len(ek) != 32 {
		return domain.SyncDryRunPreview{}, errors.New("配对串主密钥无效")
	}
	sc := domain.SyncConfig{
		Enabled:        true,
		MailboxKind:    p.MailboxKind,
		RelayURL:       p.RelayURL,
		WebDAVURL:      p.WebDAVURL,
		WebDAVUsername: p.WebDAVUsername,
		WebDAVPassword: p.WebDAVPassword,
	}
	e.mu.RLock()
	priv := e.hostPriv
	e.mu.RUnlock()
	mb, err := e.mailboxFactory(sc, p.SpaceID, priv)
	if err != nil {
		return domain.SyncDryRunPreview{}, err
	}
	defer closeMailbox(mb)
	previewEpoch := p.Epoch
	if grp, _, gErr := e.fetchGroupFrom(ctx, mb); gErr == nil && grp != nil {
		if err := verifyJoinGroupAuthority(p, *grp); err != nil {
			return domain.SyncDryRunPreview{}, err
		}
		previewEpoch = grp.Epoch
	}
	ops, err := e.collectAllRemoteOps(ctx, mb, p.SpaceID, previewEpoch, ek)
	if err != nil {
		// If relay rejects non-member before inviter approved, still allow local preview against empty remote or return clear error.
		return domain.SyncDryRunPreview{}, err
	}
	return e.store.DryRunMergePreview(ctx, p.SpaceID, ops)
}

// JoinSpace joins an existing Sync Space after creating a pre-join SQLite backup.
// strategy: "merge" (default, keeps both hosts' data using historical HLC) or "reset" (overwrites local tasks with space state).
func (e *Engine) JoinSpace(ctx context.Context, pairURI, strategy string) (*domain.SyncStatus, error) {
	e.syncOpMu.Lock()
	defer e.syncOpMu.Unlock()
	e.syncRunMu.Lock()
	e.uploadMu.Lock()
	runLocked := true
	unlockRunAndUpload := func() {
		if runLocked {
			runLocked = false
			e.uploadMu.Unlock()
			e.syncRunMu.Unlock()
		}
	}
	defer unlockRunAndUpload()

	if err := e.ensureHostIdentity(ctx); err != nil {
		return nil, err
	}
	p, err := ParseSyncPairURI(pairURI)
	if err != nil {
		return nil, err
	}
	if p.ExpiresAtMs <= 0 || e.nowFn().UTC().UnixMilli() > p.ExpiresAtMs {
		return nil, errors.New("同步配对串已过期，请重新生成配对码")
	}
	// Cross-space local DB guard (§4.2): refuse silent merge into a DIFFERENT spaceId!
	if curMeta, _ := e.store.GetSyncSpaceMeta(ctx); curMeta != nil && curMeta.SpaceID != "" && curMeta.SpaceID != p.SpaceID {
		return nil, fmt.Errorf("本机已绑定空间 %s，禁止直接混入空间 %s，请先切换独立数据目录", curMeta.SpaceID, p.SpaceID)
	}
	ek, err := connectproto.DecodeB64(p.EpochKeyB64)
	if err != nil || len(ek) != 32 {
		return nil, errors.New("配对串主密钥无效")
	}

	// Always create a pre-join hot backup before mutating local DB (§7.2).
	backupPath, bErr := e.store.CreateBackup(ctx, "pre-join")
	if bErr != nil {
		return nil, fmt.Errorf("创建入组前备份失败: %w", bErr)
	}

	e.mu.RLock()
	hostID, hostName, hostPriv := e.hostID, e.hostName, e.hostPriv
	e.mu.RUnlock()

	// Validate mailbox connectivity & group.json BEFORE persisting settings so failed join never corrupts AppSettings.
	curCfg, _ := e.store.LoadSettings(ctx)
	candidateSC := curCfg.EffectiveSyncConfig()
	candidateSC.Enabled = true
	candidateSC.MailboxKind = p.MailboxKind
	if p.RelayURL != "" {
		candidateSC.RelayURL = p.RelayURL
	}
	if p.WebDAVURL != "" {
		candidateSC.WebDAVURL = p.WebDAVURL
	}
	if p.WebDAVUsername != "" {
		candidateSC.WebDAVUsername = p.WebDAVUsername
	}
	if p.WebDAVPassword != "" {
		candidateSC.WebDAVPassword = p.WebDAVPassword
	}
	mb, err := e.mailboxFactory(candidateSC, p.SpaceID, hostPriv)
	if err != nil {
		return nil, err
	}
	installedMB := false
	defer func() {
		if !installedMB {
			closeMailbox(mb)
		}
	}()
	grp, grpETag, gErr := e.fetchGroupFrom(ctx, mb)
	if gErr != nil || grp == nil {
		return nil, fmt.Errorf("无法读取或校验空间 group.json（请先在已有电脑批准本机入组身份码）: %w", gErr)
	}
	if err := verifyJoinGroupAuthority(p, *grp); err != nil {
		return nil, err
	}
	inGroup := false
	for _, m := range grp.Members {
		if m.HostID == hostID {
			inGroup = true
			break
		}
	}
	if !inGroup {
		return nil, errors.New("本机尚未被空间管理员批准入组，请先将本机入组身份码发送给已有电脑点击「批准新电脑加入」")
	}
	epoch := grp.Epoch
	sub, err := DeriveEpochSubkeys(ek, p.SpaceID, epoch)
	if err != nil {
		return nil, err
	}

	cfg, err := e.store.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		sc := s.EffectiveSyncConfig()
		sc.Enabled = true
		sc.MailboxKind = p.MailboxKind
		if p.RelayURL != "" {
			sc.RelayURL = p.RelayURL
		}
		if p.WebDAVURL != "" {
			sc.WebDAVURL = p.WebDAVURL
		}
		if p.WebDAVUsername != "" {
			sc.WebDAVUsername = p.WebDAVUsername
		}
		if p.WebDAVPassword != "" {
			sc.WebDAVPassword = p.WebDAVPassword
		}
		s.Sync = &sc
		return nil
	})
	if err != nil {
		return nil, err
	}
	sc := cfg.EffectiveSyncConfig()

	if strategy == "reset" {
		// Clear all syncable tables cleanly before applying remote space state (#10e).
		if err := e.store.ResetSyncableTablesForSpaceJoin(ctx); err != nil {
			return nil, fmt.Errorf("清空本地待覆盖数据失败: %w", err)
		}
	}

	now := e.nowFn().UTC()
	lastCompact := now
	meta := domain.SyncSpaceMeta{
		SpaceID:          p.SpaceID,
		SpacePubKey:      p.SpacePubKey,
		RecoveryXPub:     p.RecoveryXPub,
		GroupEpoch:       epoch,
		MailboxKind:      sc.MailboxKind,
		SyncCredentials:  sc.SyncCredentials,
		MachineGUIDHash:  MachineGUIDHash(),
		HostID:           hostID,
		HostName:         hostName,
		EpochKeyB64:      connectproto.EncodeB64(ek),
		LastGroup:        cloneGroupPtr(grp),
		LastCompactionAt: &lastCompact,
		UpdatedAt:        now,
	}
	if err := e.store.SaveSyncSpaceMeta(ctx, meta); err != nil {
		return nil, err
	}

	e.mu.Lock()
	prevMB := e.mb
	e.cfg = sc
	e.meta = &meta
	e.group = grp
	e.groupETag = grpETag
	e.epochKey = ek
	e.subkeys = sub
	e.mb = mb
	installedMB = true
	e.leases = e.newLeaseManager(mb, p.SpaceID, epoch, hostID, hostName, sub, e.clock)
	e.lastCompactionAt = now
	e.resetHostListCachesLocked()
	e.peerProfileHTTPETags = make(map[string]string)
	e.uploadedBlobs = make(map[string]bool)
	e.uploadedBlobsSeeded = false
	e.uploadedBlobRetryAfter = make(map[string]time.Time)
	e.lastHotPushedOpID = ""
	e.enabled = true
	e.state = "idle"
	e.lastError = ""
	e.mu.Unlock()
	if prevMB != mb {
		closeMailbox(prevMB)
	}

	e.store.SetSyncCredentialsEnabled(sc.SyncCredentials)
	e.store.SetSyncRecorder(hostID, e.clock.Next)
	// Release syncRunMu & uploadMu (while keeping syncOpMu) before calling SyncOnce (which locks syncRunMu -> uploadMu).
	unlockRunAndUpload()

	// 1) Pull & apply all existing remote snapshots and op chunks first.
	if err := e.SyncOnce(ctx); err != nil {
		if strategy == "reset" && backupPath != "" {
			return e.Status(ctx), fmt.Errorf("远端同步拉取失败（本地入组前备份位于 %s）: %w", backupPath, err)
		}
		return e.Status(ctx), err
	}
	// 2) If merging existing local data, export local baseline with real historical updated_at HLCs.
	if strategy != "reset" {
		if baseOps, bErr := e.store.ExportBaselineOps(ctx, hostID, sc.AttachmentMaxAgeDay); bErr == nil && len(baseOps) > 0 {
			_ = e.uploadSnapshot(ctx, baseOps, false)
		}
	}
	e.emitMembersChanged(ctx)
	e.emitStatus(ctx)
	e.notifyRestartWake()
	return e.Status(ctx), nil
}

// RecoverSpaceWithMnemonic performs complete 24-word disaster recovery across any number of prior key rotations (§4.2).
// Exempt from inviteToken because the root SpaceSignPriv signs the new group epoch directly.
func (e *Engine) RecoverSpaceWithMnemonic(ctx context.Context, phrase string, req CreateSpaceRequest) (*domain.SyncStatus, error) {
	e.syncOpMu.Lock()
	defer e.syncOpMu.Unlock()
	e.syncRunMu.Lock()
	e.uploadMu.Lock()
	runLocked := true
	unlockRunAndUpload := func() {
		if runLocked {
			runLocked = false
			e.uploadMu.Unlock()
			e.syncRunMu.Unlock()
		}
	}
	defer unlockRunAndUpload()

	if err := e.ensureHostIdentity(ctx); err != nil {
		return nil, err
	}
	seed, err := DecodeMnemonic(phrase)
	if err != nil {
		return nil, err
	}
	root, err := DeriveSpaceRootKeys(seed)
	if err != nil {
		return nil, err
	}

	cfg, err := e.store.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		sc := s.EffectiveSyncConfig()
		sc.Enabled = true
		if req.MailboxKind != "" {
			sc.MailboxKind = req.MailboxKind
		}
		if req.RelayURL != "" {
			sc.RelayURL = strings.TrimRight(strings.TrimSpace(req.RelayURL), "/")
		}
		if req.WebDAVURL != "" {
			sc.WebDAVURL = strings.TrimRight(strings.TrimSpace(req.WebDAVURL), "/")
		}
		if req.WebDAVUsername != "" {
			sc.WebDAVUsername = req.WebDAVUsername
		}
		if req.WebDAVPassword != "" {
			sc.WebDAVPassword = req.WebDAVPassword
		}
		s.Sync = &sc
		return nil
	})
	if err != nil {
		return nil, err
	}
	sc := cfg.EffectiveSyncConfig()

	// Authenticate as root SpaceSignPriv to read latest group.json and register this recovered host.
	rootMB, err := e.mailboxFactory(sc, root.SpaceID, root.SpaceSignPriv)
	if err != nil {
		return nil, err
	}
	defer closeMailbox(rootMB)
	curGroup, curETag, err := e.fetchGroupFrom(ctx, rootMB)
	if err != nil {
		return nil, fmt.Errorf("无法读取空间 group.json: %w", err)
	}
	expectedRootPub := connectproto.EncodeB64(root.SpaceSignPub)
	expectedRecXPub := connectproto.EncodeB64(root.RecoveryXPub.Bytes())
	if curGroup.SpaceID != root.SpaceID || curGroup.SpacePubKey != expectedRootPub || curGroup.RecoveryXPub != expectedRecXPub {
		return nil, errors.New("空间 group.json 身份与 24 词恢复口令不匹配")
	}
	if err := VerifyGroupSignature(*curGroup); err != nil {
		return nil, fmt.Errorf("空间 group.json 签名校验失败: %w", err)
	}
	signerValid := curGroup.SignerPubKey == expectedRootPub
	if !signerValid {
		for _, m := range curGroup.Members {
			if m.Role == domain.SyncRoleDesktopAdmin && m.HostID == curGroup.SignerHostID && m.PubKey == curGroup.SignerPubKey {
				signerValid = true
				break
			}
		}
	}
	if !signerValid {
		return nil, errors.New("空间 group.json 签名者不在有效管理员成员中")
	}
	recWrap, ok := curGroup.WrappedEpochKeys["recovery"]
	if !ok {
		return nil, errors.New("group.json 缺少灾备封装密钥")
	}
	epochKey, err := UnwrapEpochKey(recWrap, root.RecoveryXPriv, root.SpaceID, curGroup.Epoch)
	if err != nil {
		return nil, fmt.Errorf("灾备密钥解封失败: %w", err)
	}

	e.mu.RLock()
	hostID, hostName := e.hostID, e.hostName
	hostPub, hostPriv, hostXPriv := e.hostPub, e.hostPriv, e.hostXPriv
	e.mu.RUnlock()

	// Register this recovered desktop as desktop_admin in epoch+1 signed by root key.
	nextGroup := *curGroup
	nextGroup.Epoch = curGroup.Epoch + 1
	nextGroup.Members = append([]domain.SyncGroupMember(nil), curGroup.Members...)
	newMember := domain.SyncGroupMember{
		HostID:       hostID,
		HostName:     hostName,
		Role:         domain.SyncRoleDesktopAdmin,
		PubKey:       connectproto.EncodeB64(hostPub),
		X25519PubKey: connectproto.EncodeB64(hostXPriv.PublicKey().Bytes()),
		AddedAt:      e.nowFn().UTC(),
		AddedBy:      "root",
	}
	replaced := false
	for i := range nextGroup.Members {
		if nextGroup.Members[i].HostID == hostID {
			nextGroup.Members[i] = newMember
			replaced = true
			break
		}
	}
	if !replaced {
		nextGroup.Members = append(nextGroup.Members, newMember)
	}
	nextGroup.WrappedEpochKeys = make(map[string]domain.WrappedEpochKey, len(nextGroup.Members)+1)
	for _, m := range nextGroup.Members {
		if m.X25519PubKey != "" {
			if xPub, dErr := connectproto.DecodeB64(m.X25519PubKey); dErr == nil {
				if w, wErr := WrapEpochKey(epochKey, xPub, root.SpaceID, nextGroup.Epoch); wErr == nil {
					nextGroup.WrappedEpochKeys[m.HostID] = w
				}
			}
		}
	}
	wRec, err := WrapEpochKey(epochKey, root.RecoveryXPub.Bytes(), root.SpaceID, nextGroup.Epoch)
	if err != nil {
		return nil, err
	}
	nextGroup.WrappedEpochKeys["recovery"] = wRec
	if err := SignGroup(&nextGroup, "root", root.SpaceSignPriv); err != nil {
		return nil, err
	}
	gRaw, _ := json.Marshal(nextGroup)
	newETag, err := rootMB.PutIfMatch(ctx, "group.json", gRaw, curETag)
	if err != nil {
		return nil, fmt.Errorf("注册灾备恢复主机失败: %w", err)
	}

	// Switch to normal member-authenticated mailbox now that hostID is in group.json.
	mb, err := e.mailboxFactory(sc, root.SpaceID, hostPriv)
	if err != nil {
		return nil, err
	}
	installedMB := false
	defer func() {
		if !installedMB {
			closeMailbox(mb)
		}
	}()
	sub, err := DeriveEpochSubkeys(epochKey, root.SpaceID, nextGroup.Epoch)
	if err != nil {
		return nil, err
	}
	now := e.nowFn().UTC()
	lastCompact := now
	meta := domain.SyncSpaceMeta{
		SpaceID:          root.SpaceID,
		SpacePubKey:      nextGroup.SpacePubKey,
		RecoveryXPub:     nextGroup.RecoveryXPub,
		GroupEpoch:       nextGroup.Epoch,
		MailboxKind:      sc.MailboxKind,
		SyncCredentials:  sc.SyncCredentials,
		MachineGUIDHash:  MachineGUIDHash(),
		HostID:           hostID,
		HostName:         hostName,
		EpochKeyB64:      connectproto.EncodeB64(epochKey),
		LastGroup:        cloneGroupPtr(&nextGroup),
		LastCompactionAt: &lastCompact,
		UpdatedAt:        now,
	}
	if err := e.store.SaveSyncSpaceMeta(ctx, meta); err != nil {
		return nil, err
	}

	e.mu.Lock()
	prevMB := e.mb
	e.cfg = sc
	e.meta = &meta
	e.group = &nextGroup
	e.groupETag = newETag
	e.epochKey = epochKey
	e.subkeys = sub
	e.mb = mb
	installedMB = true
	e.leases = e.newLeaseManager(mb, root.SpaceID, nextGroup.Epoch, hostID, hostName, sub, e.clock)
	e.lastCompactionAt = now
	e.resetHostListCachesLocked()
	e.peerProfileHTTPETags = make(map[string]string)
	e.uploadedBlobs = make(map[string]bool)
	e.uploadedBlobsSeeded = false
	e.uploadedBlobRetryAfter = make(map[string]time.Time)
	e.lastHotPushedOpID = ""
	e.enabled = true
	e.state = "idle"
	e.lastError = ""
	e.mu.Unlock()
	if prevMB != mb {
		closeMailbox(prevMB)
	}

	e.store.SetSyncCredentialsEnabled(sc.SyncCredentials)
	e.store.SetSyncRecorder(hostID, e.clock.Next)
	unlockRunAndUpload()

	// Decrypt & apply history from curGroup.Epoch (previous epoch objects) and current epoch.
	if prevOps, pErr := e.collectAllRemoteOps(ctx, mb, root.SpaceID, curGroup.Epoch, epochKey); pErr == nil && len(prevOps) > 0 {
		validPrev := make([]domain.SyncOp, 0, len(prevOps))
		for _, op := range prevOps {
			if drift, hErr := e.clock.Receive(op.HLC); hErr != nil || drift {
				continue
			}
			validPrev = append(validPrev, op)
		}
		if summary, aErr := e.store.ApplyRemoteSyncOpsBatchDetailed(ctx, validPrev); aErr == nil && summary.Applied > 0 {
			e.notifyRemoteChanges(ctx, summary)
		}
	}
	_ = e.SyncOnce(ctx)
	e.emitMembersChanged(ctx)
	e.emitStatus(ctx)
	e.notifyRestartWake()
	return e.Status(ctx), nil
}

// RevokeMember removes targetHostID from group.json, rotates to a fresh random EpochMasterKey,
// re-wraps it for remaining members + SpaceRecoveryX25519PubKey, uploads a re-encrypted snapshot,
// and physically deletes old-epoch chunks & snapshots from the mailbox (§7.1).
func (e *Engine) RevokeMember(ctx context.Context, targetHostID string) (*domain.SyncStatus, error) {
	e.syncOpMu.Lock()
	defer e.syncOpMu.Unlock()
	e.syncRunMu.Lock()
	defer e.syncRunMu.Unlock()
	e.uploadMu.Lock()
	defer e.uploadMu.Unlock()

	targetHostID = strings.TrimSpace(targetHostID)
	e.mu.RLock()
	if !e.enabled || e.mb == nil || e.meta == nil {
		e.mu.RUnlock()
		return nil, errors.New("同步未启用")
	}
	mb := e.mb
	selfHostID := e.hostID
	hostPriv := e.hostPriv
	metaCopy := *e.meta
	localGrp := cloneGroupPtr(e.group)
	spaceID := metaCopy.SpaceID
	attachDays := e.cfg.AttachmentMaxAgeDay
	oldEpochKey := append([]byte(nil), e.epochKey...)
	oldSub := e.subkeys
	e.mu.RUnlock()

	if targetHostID == "" || targetHostID == selfHostID {
		return nil, errors.New("不能吊销本机")
	}

	cur, curETag, err := e.fetchGroupFrom(ctx, mb)
	if err != nil {
		return nil, err
	}
	if err := validateFetchedGroupAgainstLocal(metaCopy, localGrp, *cur); err != nil {
		return nil, err
	}
	kept := make([]domain.SyncGroupMember, 0, len(cur.Members))
	removed := false
	for _, m := range cur.Members {
		if m.HostID == targetHostID {
			removed = true
			continue
		}
		kept = append(kept, m)
	}
	if !removed {
		return e.Status(ctx), nil
	}

	// Pull surviving peers' latest unpulled ops and blob references into local SQLite
	// BEFORE snapshotting old objects, gathering liveBlobRefs, rotating group.json, or deleting any mailbox objects.
	e.mu.Lock()
	e.resetHostListCachesLocked()
	e.mu.Unlock()
	if _, pErr := e.pullRemoteHosts(ctx); pErr != nil {
		return nil, fmt.Errorf("吊销成员前拉取远端最新数据失败，已中止以防数据丢失: %w", pErr)
	}

	// List all old objects & blobs BEFORE rotating so we can re-encrypt live blobs and purge old-epoch data.
	oldObjs, _ := mb.List(ctx, "hosts/")
	oldBlobs, blobListErr := mb.List(ctx, "blobs/")
	liveBlobRefs := make(map[string]bool)
	liveRefsErr := error(nil)
	if storeRefs, rErr := e.store.ListReferencedBlobHashes(ctx); rErr == nil {
		for h := range storeRefs {
			if nh := strings.ToLower(strings.TrimSpace(h)); nh != "" {
				liveBlobRefs[nh] = true
			}
		}
	} else {
		liveRefsErr = rErr
	}
	if runs, rErr := e.store.ListActiveTaskRuns(ctx, 30*24*time.Hour); rErr == nil {
		for _, r := range runs {
			if nh := strings.ToLower(strings.TrimSpace(r.DeltaBlobSHA256)); nh != "" {
				liveBlobRefs[nh] = true
			}
		}
	} else if liveRefsErr == nil {
		liveRefsErr = rErr
	}

	newEpoch := cur.Epoch + 1
	newEpochKey, err := GenerateEpochMasterKey()
	if err != nil {
		return nil, err
	}
	wrapped := make(map[string]domain.WrappedEpochKey, len(kept)+1)
	for _, m := range kept {
		if m.X25519PubKey != "" {
			if xPub, dErr := connectproto.DecodeB64(m.X25519PubKey); dErr == nil {
				if w, wErr := WrapEpochKey(newEpochKey, xPub, spaceID, newEpoch); wErr == nil {
					wrapped[m.HostID] = w
				}
			}
		}
	}
	if recPub, dErr := connectproto.DecodeB64(cur.RecoveryXPub); dErr == nil {
		wRec, wErr := WrapEpochKey(newEpochKey, recPub, spaceID, newEpoch)
		if wErr != nil {
			return nil, wErr
		}
		wrapped["recovery"] = wRec
	}

	nextGroup := domain.SyncSpaceGroup{
		ProtocolMajor:    domain.SyncProtocolMajor,
		ProtocolMinor:    domain.SyncProtocolMinor,
		SpaceID:          spaceID,
		SpacePubKey:      cur.SpacePubKey,
		RecoveryXPub:     cur.RecoveryXPub,
		Epoch:            newEpoch,
		AccountID:        cur.AccountID,
		Members:          kept,
		WrappedEpochKeys: wrapped,
	}
	if err := SignGroup(&nextGroup, selfHostID, hostPriv); err != nil {
		return nil, err
	}
	raw, _ := json.Marshal(nextGroup)
	newETag, err := mb.PutIfMatch(ctx, "group.json", raw, curETag)
	if err != nil {
		return nil, err
	}

	newSub, err := DeriveEpochSubkeys(newEpochKey, spaceID, newEpoch)
	if err != nil {
		return nil, err
	}

	// Before switching e.epochKey to newEpochKey, re-encrypt all live blobs under newSub.BlobKey
	// and delete unreferenced/stale blobs so the revoked member cannot read orphaned blobs.
	reencryptedBlobs := make(map[string]bool)
	if blobListErr == nil && len(oldBlobs) > 0 {
		oldEpoch := cur.Epoch
		if oldEpoch < 1 {
			oldEpoch = metaCopy.GroupEpoch
		}
		for _, b := range oldBlobs {
			hash := strings.ToLower(strings.TrimSuffix(filepath.Base(b.Key), ".enc"))
			if liveBlobRefs[hash] {
				ct, _, gErr := mb.Get(ctx, b.Key)
				if gErr != nil {
					continue
				}
				plain, isRawBlob, decOK := decryptBlobWithOldEpochKey(oldEpochKey, oldSub, spaceID, oldEpoch, hash, b.Key, ct)
				if !decOK {
					continue
				}
				var newCT []byte
				var encErr error
				if isRawBlob {
					aad := []byte(spaceID + "|blob|" + hash)
					newCT, encErr = encryptRawAESGCMWithAEAD(newSub.BlobAEAD, newSub.BlobKey, aad, plain)
				} else if newSub.BlobAEAD != nil {
					newCT, encErr = EncryptObjectWithAEAD(newSub.BlobAEAD, spaceID, newEpoch, "blob", b.Key, plain)
				} else {
					newCT, encErr = EncryptObject(newSub.BlobKey, spaceID, newEpoch, "blob", b.Key, plain)
				}
				if encErr == nil {
					if _, pErr := mb.Put(ctx, b.Key, newCT); pErr == nil {
						reencryptedBlobs[hash] = true
					}
				}
			} else if liveRefsErr == nil {
				_ = mb.Delete(ctx, b.Key, "")
			}
		}
	}

	e.mu.Lock()
	e.group = &nextGroup
	e.groupETag = newETag
	e.epochKey = newEpochKey
	e.subkeys = newSub
	e.meta.GroupEpoch = newEpoch
	e.meta.EpochKeyB64 = connectproto.EncodeB64(newEpochKey)
	e.meta.LastGroup = cloneGroupPtr(&nextGroup)
	e.meta.UpdatedAt = e.nowFn().UTC()
	metaCopy = *e.meta
	e.uploadedBlobs = reencryptedBlobs
	e.uploadedBlobsSeeded = true
	e.uploadedBlobRetryAfter = make(map[string]time.Time)
	e.resetHostListCachesLocked()
	newLM := e.newLeaseManager(mb, spaceID, newEpoch, e.hostID, e.hostName, newSub, e.clock)
	e.leases = newLM
	e.mu.Unlock()
	_ = e.store.SaveSyncSpaceMeta(ctx, metaCopy)

	// Clean up execution policy if the revoked member appeared in SyncExecHostOrder or SyncPreferredExecHostID.
	if e.store != nil {
		if cfg, cErr := e.store.LoadSettings(ctx); cErr == nil {
			changed := false
			nextOrder := make([]string, 0, len(cfg.SyncExecHostOrder))
			for _, hid := range cfg.SyncExecHostOrder {
				trimmed := strings.TrimSpace(hid)
				if trimmed == "" || strings.EqualFold(trimmed, targetHostID) {
					if strings.EqualFold(trimmed, targetHostID) {
						changed = true
					}
					continue
				}
				nextOrder = append(nextOrder, trimmed)
			}
			if strings.EqualFold(strings.TrimSpace(cfg.SyncPreferredExecHostID), targetHostID) {
				changed = true
			}
			if changed {
				curMode := domain.NormalizeSyncExecMode(cfg.SyncExecMode)
				if strings.TrimSpace(cfg.SyncExecMode) == "" && strings.TrimSpace(cfg.SyncPreferredExecHostID) != "" {
					curMode = domain.SyncExecModeOrdered
				}
				nextMode := curMode
				if nextMode == domain.SyncExecModeOrdered && len(nextOrder) == 0 {
					nextMode = domain.SyncExecModeAuto
				}
				if _, _, sErr := e.store.SetSyncExecPolicy(ctx, nextMode, nextOrder); sErr == nil {
					e.NotifyLocalWrite()
				}
			}
		}
	}

	// Re-acquire active held leases under the rotated LeasePathKey/LeaseKey.
	e.migrateHeldLeases(ctx, newLM, true, mb)

	// Re-encrypt full merged snapshot under the new epoch key BEFORE deleting any old objects.
	snapOps, sErr := e.store.ExportBaselineOps(ctx, selfHostID, attachDays)
	if sErr != nil {
		return e.Status(ctx), fmt.Errorf("轮换密钥后导出新快照失败（已保留旧快照避免数据丢失）: %w", sErr)
	}
	if uErr := e.uploadSnapshot(ctx, snapOps, true); uErr != nil {
		return e.Status(ctx), fmt.Errorf("轮换密钥后上传新快照失败（已保留旧快照避免数据丢失）: %w", uErr)
	}
	// Physically delete old-epoch chunks & old snapshots from the mailbox only after new snapshot succeeded (§7.1).
	for _, obj := range oldObjs {
		if strings.Contains(obj.Key, "/ops/") || strings.Contains(obj.Key, "/snapshots/") {
			_ = mb.Delete(ctx, obj.Key, "")
		}
	}
	// Re-publish self profile.enc under newSub.OpsKey so surviving peers can read it immediately.
	_ = e.publishProfile(ctx)

	e.emitMembersChanged(ctx)
	e.emitStatus(ctx)
	return e.Status(ctx), nil
}

// decryptBlobWithOldEpochKey tries both attachment blob AAD (spaceID|blob|hash) and workspace-delta
// EncryptObject AAD across oldEpoch down to sameKeyEpochLookback.
func decryptBlobWithOldEpochKey(oldEpochKey []byte, oldSub *EpochSubkeys, spaceID string, oldEpoch int, hash, objKey string, ct []byte) (plain []byte, isRawBlob bool, ok bool) {
	rawAAD := []byte(spaceID + "|blob|" + hash)
	trySub := func(sub *EpochSubkeys, ep int) ([]byte, bool, bool) {
		if sub == nil || len(sub.BlobKey) != 32 {
			return nil, false, false
		}
		if pt, err := decryptRawAESGCMWithAEAD(sub.BlobAEAD, sub.BlobKey, rawAAD, ct); err == nil {
			return pt, true, true
		}
		if sub.BlobAEAD != nil {
			if pt, err := DecryptObjectWithAEAD(sub.BlobAEAD, spaceID, ep, "blob", objKey, ct); err == nil {
				return pt, false, true
			}
		} else if pt, err := DecryptObject(sub.BlobKey, spaceID, ep, "blob", objKey, ct); err == nil {
			return pt, false, true
		}
		return nil, false, false
	}
	if pt, raw, hit := trySub(oldSub, oldEpoch); hit {
		return pt, raw, true
	}
	if len(oldEpochKey) != 32 {
		return nil, false, false
	}
	minEpoch := oldEpoch - sameKeyEpochLookback
	if minEpoch < 1 {
		minEpoch = 1
	}
	for ep := oldEpoch; ep >= minEpoch; ep-- {
		sub, err := DeriveEpochSubkeys(oldEpochKey, spaceID, ep)
		if err != nil {
			continue
		}
		if pt, raw, hit := trySub(sub, ep); hit {
			return pt, raw, true
		}
	}
	return nil, false, false
}

// migrateHeldLeases preserves active held leases across same-key epoch increments (renewing under
// the new epoch on the identical epoch-independent path) or re-acquires them under rotated keys.
func (e *Engine) migrateHeldLeases(ctx context.Context, newLM *LeaseManager, keyRotated bool, oldMB mailbox.SyncMailbox) {
	if newLM == nil {
		return
	}
	now := e.nowFn().UTC()
	nowMs := now.UnixMilli()
	e.mu.RLock()
	active := make([]LeaseHandle, 0, len(e.heldLeases))
	for _, h := range e.heldLeases {
		if h != nil && h.Payload.ExpiresAtMs > nowMs {
			active = append(active, *h)
		}
	}
	e.mu.RUnlock()
	if len(active) == 0 {
		return
	}
	for _, h := range active {
		rem := time.Duration(h.Payload.ExpiresAtMs-nowMs) * time.Millisecond
		if rem < 15*time.Second {
			rem = 15 * time.Second
		}
		if !keyRotated {
			// Same epochKey -> LeasePathKey & ObjectKey are unchanged; re-encrypt lease at new epoch.
			hCopy := h
			if err := newLM.Renew(ctx, &hCopy, rem); err == nil {
				e.mu.Lock()
				if cur, ok := e.heldLeases[h.LogicalName]; ok && cur != nil && cur.Payload.ClaimID == h.Payload.ClaimID {
					updated := hCopy
					e.heldLeases[h.LogicalName] = &updated
				}
				e.mu.Unlock()
			}
			continue
		}
		// Key rotated -> LeasePathKey changed; acquire under new key and best-effort clean old key.
		newH, err := newLM.Acquire(ctx, h.LogicalName, h.Payload.RunID, rem)
		if err == nil && newH != nil {
			e.mu.Lock()
			if cur, ok := e.heldLeases[h.LogicalName]; ok && cur != nil && cur.Payload.ClaimID == h.Payload.ClaimID {
				e.heldLeases[h.LogicalName] = newH
			}
			e.mu.Unlock()
			if oldMB != nil && h.ObjectKey != "" && (oldMB != newLM.mb || h.ObjectKey != newH.ObjectKey) {
				_ = oldMB.Delete(ctx, h.ObjectKey, "")
			}
		}
	}
}

// MigrateMailbox smoothly migrates an existing Sync Space from one mailbox backend to another (e.g. WebDAV <-> Relay)
// while writing a signed mailbox_migrated pointer to the old mailbox (§7.1).
func (e *Engine) MigrateMailbox(ctx context.Context, req CreateSpaceRequest) (*domain.SyncStatus, error) {
	e.syncOpMu.Lock()
	defer e.syncOpMu.Unlock()
	e.syncRunMu.Lock()
	defer e.syncRunMu.Unlock()
	e.uploadMu.Lock()
	defer e.uploadMu.Unlock()

	e.mu.RLock()
	if !e.enabled || e.meta == nil || e.group == nil || len(e.epochKey) != 32 {
		e.mu.RUnlock()
		return nil, errors.New("请先启用同步空间")
	}
	oldMB := e.mb
	meta := *e.meta
	group := *e.group
	hostID := e.hostID
	hostPriv := e.hostPriv
	hostPub := e.hostPub
	attachDays := e.cfg.AttachmentMaxAgeDay
	e.mu.RUnlock()

	newCfg := domain.SyncConfig{
		Enabled:             true,
		MailboxKind:         req.MailboxKind,
		RelayURL:            strings.TrimRight(strings.TrimSpace(req.RelayURL), "/"),
		WebDAVURL:           strings.TrimRight(strings.TrimSpace(req.WebDAVURL), "/"),
		WebDAVUsername:      req.WebDAVUsername,
		WebDAVPassword:      req.WebDAVPassword,
		AttachmentMaxAgeDay: attachDays,
	}
	newMB, err := e.mailboxFactory(newCfg, meta.SpaceID, hostPriv)
	if err != nil {
		return nil, err
	}
	installedMB := false
	defer func() {
		if !installedMB {
			closeMailbox(newMB)
		}
	}()
	var newGroupETag string
	if rm, ok := newMB.(*mailbox.RelayMailbox); ok {
		etag, _, initErr := rm.InitSpace(ctx, group, req.InviteToken)
		if initErr != nil {
			// If space already initialized on target relay, fetch current group ETag and update via PutIfMatch.
			gRaw, _ := json.Marshal(group)
			_, curETag, gErr := newMB.Get(ctx, "group.json")
			if gErr != nil || strings.TrimSpace(curETag) == "" {
				return nil, initErr
			}
			etag, pErr := newMB.PutIfMatch(ctx, "group.json", gRaw, curETag)
			if pErr != nil {
				return nil, pErr
			}
			newGroupETag = etag
		} else {
			newGroupETag = etag
		}
	} else {
		gRaw, _ := json.Marshal(group)
		etag, pErr := newMB.Put(ctx, "group.json", gRaw)
		if pErr != nil {
			return nil, pErr
		}
		newGroupETag = etag
	}

	now := e.nowFn().UTC()
	// Switch engine to new mailbox and upload full merged snapshot.
	e.mu.Lock()
	prevMB := e.mb
	e.mb = newMB
	installedMB = true
	e.groupETag = newGroupETag
	e.migratedToURL = ""
	e.cfg.MailboxKind = newCfg.MailboxKind
	if newCfg.RelayURL != "" {
		e.cfg.RelayURL = newCfg.RelayURL
	}
	if newCfg.WebDAVURL != "" {
		e.cfg.WebDAVURL = newCfg.WebDAVURL
	}
	if newCfg.MailboxKind == domain.SyncMailboxWebDAV {
		e.cfg.WebDAVUsername = newCfg.WebDAVUsername
		if newCfg.WebDAVPassword != "" {
			e.cfg.WebDAVPassword = newCfg.WebDAVPassword
		}
	}
	if e.meta != nil {
		e.meta.MailboxKind = newCfg.MailboxKind
		e.meta.LastGroup = cloneGroupPtr(&group)
		e.meta.UpdatedAt = now
	}
	newLM := e.newLeaseManager(newMB, meta.SpaceID, meta.GroupEpoch, e.hostID, e.hostName, e.subkeys, e.clock)
	e.leases = newLM
	e.resetHostListCachesLocked()
	e.peerProfileHTTPETags = make(map[string]string)
	e.uploadedBlobs = make(map[string]bool)
	e.uploadedBlobsSeeded = false
	e.uploadedBlobRetryAfter = make(map[string]time.Time)
	e.mu.Unlock()
	if prevMB != nil && prevMB != newMB {
		defer closeMailbox(prevMB)
	}
	e.migrateHeldLeases(ctx, newLM, true, prevMB)

	if baseOps, bErr := e.store.ExportBaselineOps(ctx, hostID, attachDays); bErr == nil {
		_ = e.uploadSnapshot(ctx, baseOps, false)
	}
	_ = e.publishProfile(ctx)

	// Persist updated settings & space meta.
	_, _ = e.store.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		sc := s.EffectiveSyncConfig()
		sc.MailboxKind = newCfg.MailboxKind
		if newCfg.RelayURL != "" {
			sc.RelayURL = newCfg.RelayURL
		}
		if newCfg.WebDAVURL != "" {
			sc.WebDAVURL = newCfg.WebDAVURL
		}
		if newCfg.MailboxKind == domain.SyncMailboxWebDAV {
			sc.WebDAVUsername = newCfg.WebDAVUsername
			if newCfg.WebDAVPassword != "" {
				sc.WebDAVPassword = newCfg.WebDAVPassword
			}
		}
		s.Sync = &sc
		return nil
	})
	meta.MailboxKind = newCfg.MailboxKind
	meta.LastGroup = cloneGroupPtr(&group)
	meta.UpdatedAt = now
	_ = e.store.SaveSyncSpaceMeta(ctx, meta)

	// Best-effort signed migration pointer on old mailbox so other peers detect the migration.
	if oldMB != nil {
		newURL := newCfg.RelayURL
		if newCfg.MailboxKind == domain.SyncMailboxWebDAV {
			newURL = newCfg.WebDAVURL
		}
		ptr := MailboxMigrationPointer{
			SpaceID:      meta.SpaceID,
			NewKind:      newCfg.MailboxKind,
			NewURL:       newURL,
			SignerHostID: hostID,
			SignerPubKey: connectproto.EncodeB64(hostPub),
			MigratedAt:   e.nowFn().UTC(),
		}
		signMsg := fmt.Sprintf("mailbox_migrated|%s|%s|%s|%s", ptr.SpaceID, ptr.NewKind, ptr.NewURL, ptr.MigratedAt.Format(time.RFC3339Nano))
		ptr.Signature = connectproto.EncodeB64(ed25519.Sign(hostPriv, []byte(signMsg)))
		if b, mErr := json.Marshal(ptr); mErr == nil {
			_, _ = oldMB.Put(ctx, "mailbox_migrated.json", b)
		}
	}

	e.emitStatus(ctx)
	e.notifyRestartWake()
	return e.Status(ctx), nil
}

func (e *Engine) notifyRestartWake() {
	select {
	case e.restartWakeCh <- struct{}{}:
	default:
	}
}

func isWakeRelevantKey(key string) bool {
	if key == "" {
		return true
	}
	if strings.HasSuffix(key, "/profile.enc") || strings.HasPrefix(key, "leases/") {
		return false
	}
	return true
}

func (e *Engine) handleWakeEvent(ev mailbox.WakeEvent) {
	if ev.Key == "group.json" {
		e.mu.Lock()
		e.groupCheckNeeded = true
		e.mu.Unlock()
	}
	selfID := e.SelfHostID()
	wakeHost := strings.TrimSpace(ev.HostID)
	if wakeHost == "" && strings.HasPrefix(ev.Key, "hosts/") {
		if parts := strings.Split(ev.Key, "/"); len(parts) >= 3 {
			wakeHost = strings.TrimSpace(parts[1])
		}
	}
	if wakeHost != "" && wakeHost == selfID {
		return
	}
	// Any authenticated Relay WS wake event emitted by another host proves that host just
	// wrote to the space mailbox seconds ago (even for profile.enc heartbeats or leases that
	// intentionally skip full ops/ syncs). Refresh its in-memory LastHeartbeat/Online immediately
	// so peers never falsely flap offline while actively connected!
	if wakeHost != "" && ev.HostID != selfID {
		now := e.nowFn().UTC()
		flippedOnline := false
		needProfileRefresh := false
		e.mu.Lock()
		if curPeer, ok := e.peers[wakeHost]; ok {
			wasOffline := !curPeer.Online
			if now.After(curPeer.LastHeartbeat) {
				curPeer.LastHeartbeat = now
			}
			curPeer.Online = true
			e.peers[wakeHost] = curPeer
			if wasOffline {
				flippedOnline = true
				needProfileRefresh = true
			}
		} else if strings.HasSuffix(ev.Key, "/profile.enc") {
			needProfileRefresh = true
		}
		e.mu.Unlock()
		if flippedOnline {
			e.emitStatus(e.lifecycleCtx())
		}
		if needProfileRefresh && strings.HasSuffix(ev.Key, "/profile.enc") {
			go func() {
				pCtx, cancel := context.WithTimeout(e.lifecycleCtx(), 6*time.Second)
				defer cancel()
				e.RefreshPeerProfiles(pCtx)
				e.emitStatus(pCtx)
			}()
		}
	}
	if ev.HostID != selfID && isWakeRelevantKey(ev.Key) {
		if wakeHost != "" && ev.Key != "group.json" {
			e.mu.Lock()
			if e.pendingWakeHosts == nil {
				e.pendingWakeHosts = make(map[string]bool)
			}
			e.pendingWakeHosts[wakeHost] = true
			if strings.Contains(ev.Key, "/snapshots/") {
				if e.pendingWakeSnapshots == nil {
					e.pendingWakeSnapshots = make(map[string]bool)
				}
				e.pendingWakeSnapshots[wakeHost] = true
			}
			e.mu.Unlock()
		}
		select {
		case e.wakeSyncCh <- struct{}{}:
		default:
		}
	}
}

// RunLoop executes the background debounced uploader, adaptive poller, Relay WS wake listener,
// periodic compaction, and 7-day orphan blob GC until ctx is canceled.
func (e *Engine) RunLoop(ctx context.Context) {
	var debounceTimer *time.Timer
	var debounceC <-chan time.Time
	var wakeSyncTimer *time.Timer
	var wakeSyncC <-chan time.Time
	defer func() {
		if debounceTimer != nil {
			debounceTimer.Stop()
		}
		if wakeSyncTimer != nil {
			wakeSyncTimer.Stop()
		}
		e.Close()
		e.workersWG.Wait()
	}()
	if e.SelfHostID() == "" {
		_ = e.Init(ctx)
	}

	var triggerUploadAsync func()
	triggerUploadAsync = func() {
		if !e.IsEnabled() || e.closed.Load() {
			return
		}
		e.uploadDirty.Store(true)
		if !e.uploadRunning.CompareAndSwap(false, true) {
			return
		}
		e.workersWG.Add(1)
		go func() {
			defer e.workersWG.Done()
			for e.uploadDirty.Swap(false) {
				if ctx.Err() != nil || e.closed.Load() || !e.IsEnabled() {
					e.uploadRunning.Store(false)
					return
				}
				_ = e.FlushPendingOps(ctx)
			}
			e.uploadRunning.Store(false)
			if e.uploadDirty.Load() && ctx.Err() == nil && !e.closed.Load() && e.IsEnabled() {
				triggerUploadAsync()
			}
		}()
	}

	var triggerSyncAsync func()
	triggerSyncAsync = func() {
		if !e.IsEnabled() || e.closed.Load() {
			return
		}
		e.syncDirty.Store(true)
		if !e.syncRunning.CompareAndSwap(false, true) {
			return
		}
		e.workersWG.Add(1)
		go func() {
			defer e.workersWG.Done()
			for e.syncDirty.Swap(false) {
				if ctx.Err() != nil || e.closed.Load() || !e.IsEnabled() {
					e.syncRunning.Store(false)
					return
				}
				e.mu.RLock()
				curState := e.state
				groupDirty := e.groupCheckNeeded
				e.mu.RUnlock()
				if !groupDirty && (curState == "frozen" || curState == "clone_conflict" || curState == "upgrade_required" || curState == "error" || curState == "quota_exceeded") {
					e.syncRunning.Store(false)
					return
				}
				_ = e.SyncOnce(ctx)
			}
			e.syncRunning.Store(false)
			if e.syncDirty.Load() && ctx.Err() == nil && !e.closed.Load() && e.IsEnabled() {
				triggerSyncAsync()
			}
		}()
	}

	startWSIfRelay := func() {
		e.mu.Lock()
		if e.wsCancel != nil {
			e.wsCancel()
			e.wsCancel = nil
		}
		rm, ok := e.mb.(*mailbox.RelayMailbox)
		enabled := e.enabled
		if !ok || !enabled || e.closed.Load() {
			e.mu.Unlock()
			return
		}
		wsCtx, cancel := context.WithCancel(ctx)
		e.wsCancel = cancel
		e.mu.Unlock()
		e.workersWG.Add(1)
		go func() {
			defer e.workersWG.Done()
			backoff := 2 * time.Second
			const maxBackoff = 60 * time.Second
			for {
				if wsCtx.Err() != nil {
					return
				}
				e.mu.RLock()
				curState := e.state
				e.mu.RUnlock()
				if curState == "frozen" || curState == "upgrade_required" || curState == "clone_conflict" || curState == "error" {
					select {
					case <-wsCtx.Done():
						return
					case <-time.After(30 * time.Second):
						continue
					}
				}
				connectedAt := time.Now()
				_ = rm.WatchWakeWithStatus(wsCtx, func(up bool) {
					e.mu.Lock()
					prevUp := e.wsConnected
					e.wsConnected = up
					if up {
						e.groupCheckNeeded = true
					}
					e.mu.Unlock()
					if up {
						select {
						case e.wakeSyncCh <- struct{}{}:
						default:
						}
					}
					if up != prevUp {
						select {
						case e.pollResetCh <- struct{}{}:
						default:
						}
					}
				}, func(ev mailbox.WakeEvent) {
					e.handleWakeEvent(ev)
				})
				if time.Since(connectedAt) >= 30*time.Second {
					backoff = 2 * time.Second
				}
				// Add deterministic-safe jitter (+/-20%) to prevent synchronized reconnect storms.
				jitter := time.Duration(time.Now().UnixNano()%500) * time.Millisecond
				select {
				case <-wsCtx.Done():
					return
				case <-time.After(backoff + jitter):
				}
				if backoff < maxBackoff {
					backoff *= 2
					if backoff > maxBackoff {
						backoff = maxBackoff
					}
				}
			}
		}()
	}

	startWSIfRelay()
	if e.IsEnabled() {
		triggerSyncAsync()
	}

	pollTimer := time.NewTimer(e.currentPollInterval())
	defer pollTimer.Stop()

	for {
		select {
		case <-ctx.Done():
			e.mu.Lock()
			if e.wsCancel != nil {
				e.wsCancel()
			}
			e.mu.Unlock()
			return

		case <-e.wakeUploadCh:
			if debounceTimer == nil {
				debounceTimer = time.NewTimer(uploadDebounceWindow)
				debounceC = debounceTimer.C
			} else {
				debounceTimer.Reset(uploadDebounceWindow)
			}

		case <-debounceC:
			debounceTimer = nil
			debounceC = nil
			triggerUploadAsync()

		case <-e.wakeSyncCh:
			if wakeSyncTimer == nil {
				wakeSyncTimer = time.NewTimer(350 * time.Millisecond)
				wakeSyncC = wakeSyncTimer.C
			} else {
				wakeSyncTimer.Reset(350 * time.Millisecond)
			}

		case <-wakeSyncC:
			wakeSyncTimer = nil
			wakeSyncC = nil
			triggerSyncAsync()

		case <-e.restartWakeCh:
			startWSIfRelay()

		case <-e.pollResetCh:
			if !pollTimer.Stop() {
				select {
				case <-pollTimer.C:
				default:
				}
			}
			pollTimer.Reset(e.currentPollInterval())

		case <-pollTimer.C:
			if e.IsEnabled() {
				e.mu.RLock()
				curState := e.state
				e.mu.RUnlock()
				// Respect frozen / clone_conflict / upgrade_required / quota_exceeded / revoked error halt (§4.5, §7.1).
				if curState != "frozen" && curState != "clone_conflict" && curState != "upgrade_required" && curState != "error" && curState != "quota_exceeded" {
					triggerSyncAsync()
				}
			}
			pollTimer.Reset(e.currentPollInterval())
		}
	}
}

func (e *Engine) currentPollInterval() time.Duration {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.hotSyncActive {
		return hotSyncPollInterval
	}
	switch e.activityMode {
	case "locked":
		return lockedPollInterval
	case "idle":
		if e.wsConnected && e.cfg.MailboxKind != domain.SyncMailboxWebDAV {
			return wsConnectedPollInterval
		}
		return idlePollInterval
	default:
		if e.cfg.MailboxKind == domain.SyncMailboxWebDAV {
			return webdavActivePoll
		}
		if e.wsConnected {
			return wsConnectedPollInterval
		}
		return activePollInterval
	}
}

func (e *Engine) NotifyLocalWrite() {
	if !e.IsEnabled() {
		return
	}
	select {
	case e.wakeUploadCh <- struct{}{}:
	default:
	}
}

func (e *Engine) OnSystemWake(ctx context.Context) {
	if !e.IsEnabled() {
		return
	}
	// Force-reconnect potentially half-open Relay WS and trigger one coalesced SyncOnce.
	e.notifyRestartWake()
	select {
	case e.wakeSyncCh <- struct{}{}:
	default:
	}
}

// FlushPendingOps uploads ALL pending local sync_ops in 200-op chunks (bounded by ctx deadline) and pushes LAN hot ops.
func (e *Engine) FlushPendingOps(ctx context.Context) error {
	e.uploadMu.Lock()
	defer e.uploadMu.Unlock()
	return e.flushPendingOpsLocked(ctx)
}

func (e *Engine) flushPendingOpsLocked(ctx context.Context) error {
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		e.mu.RLock()
		if !e.enabled || e.mb == nil || e.meta == nil || e.subkeys == nil || e.state == "frozen" || e.state == "clone_conflict" || e.state == "upgrade_required" || e.state == "error" || e.state == "quota_exceeded" {
			e.mu.RUnlock()
			return nil
		}
		mb := e.mb
		meta := *e.meta
		sub := e.subkeys
		hostID := e.hostID
		hotPush := e.onHotOpsPush
		lanHot := e.cfg.EnableLANHotSync
		lastHotID := e.lastHotPushedOpID
		e.mu.RUnlock()

		pending, err := e.store.ListPendingSyncOps(ctx, 200)
		if err != nil || len(pending) == 0 {
			return err
		}

		// Fast-path LAN direct hot-op push to connected same-space desktop peers.
		// Track lastHotPushedOpID so failed mailbox PUT retries do not re-push identical ops.
		if lanHot && hotPush != nil {
			toPush := pending
			if lastHotID != "" {
				lastIdx := -1
				for i := len(pending) - 1; i >= 0; i-- {
					if pending[i].OpID == lastHotID {
						lastIdx = i
						break
					}
				}
				if lastIdx >= 0 {
					toPush = pending[lastIdx+1:]
				}
			}
			if len(toPush) > 0 && !e.closed.Load() {
				e.mu.Lock()
				e.lastHotPushedOpID = toPush[len(toPush)-1].OpID
				e.mu.Unlock()
				pushBatch := append([]domain.SyncOp(nil), toPush...)
				go func(batch []domain.SyncOp) {
					pCtx, cancel := context.WithTimeout(e.lifecycleCtx(), 10*time.Second)
					defer cancel()
					hotPush(pCtx, batch)
				}(pushBatch)
			}
		}

		var clockPhysMs uint64
		e.mu.RLock()
		clk := e.clock
		e.mu.RUnlock()
		if clk != nil {
			clk.mu.Lock()
			if clk.lastPhysical > 0 {
				clockPhysMs = uint64(clk.lastPhysical)
			}
			clk.mu.Unlock()
		}

		var chunkMs uint64
		if wallMs := e.nowFn().UTC().UnixMilli(); wallMs > 0 {
			chunkMs = uint64(wallMs)
		}
		if clockPhysMs > chunkMs {
			chunkMs = clockPhysMs
		}
		for _, op := range pending {
			if parsed, pErr := ParseHLC(op.HLC); pErr == nil && parsed.PhysicalMs > 0 {
				if ms := uint64(parsed.PhysicalMs); ms > chunkMs {
					chunkMs = ms
				}
			}
		}

		e.mu.Lock()
		if e.lastChunkMs > 0 && chunkMs <= e.lastChunkMs {
			chunkMs = e.lastChunkMs + 1
		}
		e.lastChunkMs = chunkMs
		e.chunkSeq++
		seqStart := e.chunkSeq
		seqEnd := seqStart + len(pending) - 1
		e.chunkSeq = seqEnd
		e.mu.Unlock()

		// Fixed-width hex ms prefix (monotonically bounded by wall clock, op HLCs, and lastChunkMs)
		// ensures post-restart and post-clock-step chunks always sort strictly after prior chunks.
		objKey := fmt.Sprintf("hosts/%s/ops/%016x_%08d_%08d.enc", hostID, chunkMs, seqStart, seqEnd)
		env := OpChunkEnvelope{
			ProtocolMajor: domain.SyncProtocolMajor,
			ProtocolMinor: domain.SyncProtocolMinor,
			Kind:          "ops",
			SpaceID:       meta.SpaceID,
			Epoch:         meta.GroupEpoch,
			HostID:        hostID,
			CreatedAt:     e.nowFn().UTC(),
			Ops:           pending,
		}
		ct, err := e.encryptChunkWithAEAD(sub.OpsAEAD, sub.OpsKey, meta.SpaceID, meta.GroupEpoch, hostID, objKey, env)
		if err != nil {
			return err
		}
		_, err = mb.Put(ctx, objKey, ct)
		if errors.Is(err, mailbox.ErrQuotaExceeded) {
			// Emergency compaction + orphan blob GC on 507 with 10-minute cooldown to prevent retry storm (§4.5).
			e.mu.RLock()
			canEmergency := e.lastCompactionAt.IsZero() || e.nowFn().Sub(e.lastCompactionAt) >= 10*time.Minute
			e.mu.RUnlock()
			if canEmergency {
				_ = e.compactWithPolicy(ctx, true, true)
				_ = e.RunOrphanBlobGC(ctx)
				if _, retryErr := mb.Put(ctx, objKey, ct); retryErr == nil {
					err = nil
				} else {
					err = retryErr
				}
			}
			if err != nil {
				e.handleMailboxError(ctx, err)
				return err
			}
		} else if err != nil {
			e.handleMailboxError(ctx, err)
			return err
		}

		ids := make([]string, len(pending))
		for i, op := range pending {
			ids[i] = op.OpID
		}
		if err := e.store.MarkSyncOpsUploaded(ctx, ids); err != nil {
			return err
		}
		e.statusCacheMu.Lock()
		e.statusCacheValid = false
		e.statusCacheMu.Unlock()
		e.mu.Lock()
		e.opsSinceCompact += len(pending)
		e.mu.Unlock()

		if len(pending) < 200 {
			return nil
		}
	}
}

// SyncNow triggers a user-initiated synchronization cycle. Unlike background SyncOnce,
// it forces a fresh server probe even when halted in frozen / quota_exceeded / error state,
// and restarts the Relay WS wake loop upon recovering to a healthy state.
func (e *Engine) SyncNow(ctx context.Context) error {
	e.mu.Lock()
	wasHalted := e.state == "frozen" || e.state == "error" || e.state == "quota_exceeded"
	e.groupCheckNeeded = true
	if wasHalted {
		e.groupETag = ""
	}
	e.mu.Unlock()

	err := e.SyncOnce(ctx)
	if err == nil && wasHalted {
		e.mu.RLock()
		recovered := e.state != "frozen" && e.state != "error" && e.state != "quota_exceeded" && e.state != "clone_conflict" && e.state != "upgrade_required"
		e.mu.RUnlock()
		if recovered {
			e.notifyRestartWake()
		}
	}
	return err
}

// SyncOnce runs one full bidirectional synchronization cycle (group refresh, upload pending ops,
// pull remote snapshots & chunks, check dual-run conflicts, periodic compaction & orphan GC).
func (e *Engine) SyncOnce(ctx context.Context) error {
	e.syncRunMu.Lock()
	defer e.syncRunMu.Unlock()

	// Drain any already-queued wake signal so a wake received right before this cycle doesn't trigger a duplicate back-to-back SyncOnce.
	select {
	case <-e.wakeSyncCh:
	default:
	}

	e.mu.RLock()
	if !e.enabled || e.mb == nil || e.meta == nil || e.subkeys == nil {
		e.mu.RUnlock()
		return nil
	}
	if e.state == "clone_conflict" || e.state == "upgrade_required" {
		e.mu.RUnlock()
		return nil
	}
	haltedState := e.state
	haltedErr := e.lastError
	groupDirty := e.groupCheckNeeded
	mb := e.mb
	lastMigCheck := e.lastMigrationCheckAt
	e.mu.RUnlock()

	if (haltedState == "frozen" || haltedState == "error" || haltedState == "quota_exceeded") && !groupDirty {
		switch haltedState {
		case "frozen":
			return mailbox.ErrSpaceFrozen
		case "quota_exceeded":
			return mailbox.ErrQuotaExceeded
		default:
			if haltedErr != "" {
				return fmt.Errorf("%w: %s", mailbox.ErrForbidden, haltedErr)
			}
			return mailbox.ErrForbidden
		}
	}

	e.mu.Lock()
	if haltedState != "frozen" && haltedState != "error" && haltedState != "quota_exceeded" {
		e.state = "syncing"
	}
	e.evictExpiredLeasesLocked()
	e.mu.Unlock()

	// 0. Lazily probe WebDAV CAS support once per session so non-CAS servers fall back safely (§7.1).
	if wd, ok := mb.(*mailbox.WebDAVMailbox); ok {
		wd.ProbeCAS(ctx)
	}

	// 1. Refresh group.json and handle key rotations if another desktop_admin rotated epoch.
	// Skip redundant HTTP round-trip when Relay WS is connected, group is cached, and <5m elapsed without group.json wake.
	e.mu.RLock()
	skipGroup := e.wsConnected && e.group != nil && e.groupETag != "" && !e.groupCheckNeeded && !e.lastGroupCheckAt.IsZero() && e.nowFn().Sub(e.lastGroupCheckAt) < groupRefreshMinGap
	e.mu.RUnlock()
	if !skipGroup {
		if err := e.refreshGroup(ctx); err != nil {
			e.handleMailboxError(ctx, err)
			return err
		}
	}
	if haltedState == "frozen" || haltedState == "error" || haltedState == "quota_exceeded" {
		e.mu.Lock()
		e.state = "syncing"
		e.mu.Unlock()
	}

	// 2. Check for signed mailbox migration pointer (throttled to startup + every 10m to avoid 5s 404 churn).
	if lastMigCheck.IsZero() || e.nowFn().Sub(lastMigCheck) >= migrationCheckMinGap {
		e.mu.Lock()
		e.lastMigrationCheckAt = e.nowFn()
		e.mu.Unlock()
		if rawPtr, _, pErr := mb.Get(ctx, "mailbox_migrated.json"); pErr == nil && len(rawPtr) > 0 {
			var ptr MailboxMigrationPointer
			if json.Unmarshal(rawPtr, &ptr) == nil {
				e.mu.RLock()
				metaCopy := e.meta
				grpCopy := e.group
				e.mu.RUnlock()
				if verifyMigrationPointer(ptr, metaCopy, grpCopy) {
					e.mu.Lock()
					e.migratedToURL = ptr.NewURL
					e.mu.Unlock()
				}
			}
		}
	}

	// 3. Upload pending local ops, best-effort async attachment blobs & throttled host profile.
	if err := e.FlushPendingOps(ctx); err != nil {
		return err
	}
	e.triggerAsyncAttachmentBlobUpload(ctx)
	e.triggerAsyncTaskBlobBackfill(ctx)
	_ = e.publishProfileThrottled(ctx, false)

	// 4. Pull & merge remote hosts' snapshots and incremental op chunks.
	summary, err := e.pullRemoteHosts(ctx)
	if err != nil {
		e.handleMailboxError(ctx, err)
		return err
	}
	if summary.Applied > 0 {
		e.notifyRemoteChanges(ctx, summary)
	}

	// 5. Offline dual-run conflict circuit breaker (§5.2).
	e.checkDualRunConflicts(ctx)

	// 6. Periodic compaction, proactive space-pressure compaction & 24h orphan blob GC.
	nowCheck := e.nowFn().UTC()
	var usedBytes, quotaBytes int64
	if ext, ok := mb.(mailbox.ExtendedMailbox); ok {
		q := ext.LastQuota()
		usedBytes = q.UsedBytes
		quotaBytes = q.QuotaBytes
	}
	e.mu.Lock()
	if e.lastCompactionAt.IsZero() {
		if e.meta != nil && e.meta.LastCompactionAt != nil && !e.meta.LastCompactionAt.IsZero() {
			e.lastCompactionAt = e.meta.LastCompactionAt.UTC()
		} else if e.meta != nil && !e.meta.UpdatedAt.IsZero() {
			e.lastCompactionAt = e.meta.UpdatedAt.UTC()
		} else {
			e.lastCompactionAt = nowCheck
		}
	}
	spacePressure := usedBytes > 0 && quotaBytes > 0 && usedBytes*100/quotaBytes >= 25 && nowCheck.Sub(e.lastCompactionAt) >= 6*time.Hour
	needCompact := e.opsSinceCompact >= compactionOpThreshold || nowCheck.Sub(e.lastCompactionAt) >= compactionMaxAge || spacePressure
	needGC := e.lastGCAt.IsZero() || nowCheck.Sub(e.lastGCAt) >= orphanBlobGCInterval
	e.mu.Unlock()
	if spacePressure {
		_ = e.reclaimArchivedTaskBlobs(ctx)
	}
	if needCompact {
		_ = e.compactWithPolicy(ctx, true, false)
	}
	if spacePressure {
		_ = e.RunOrphanBlobGC(ctx)
	} else if needGC && !e.closed.Load() && !e.blobGCInFlight.Load() {
		go func() {
			if e.closed.Load() || e.blobGCInFlight.Load() {
				return
			}
			_, _ = e.runOrphanBlobGCWithCutoff(e.lifecycleCtx(), chunkRetentionAge, false)
		}()
	}

	now := e.nowFn().UTC()
	e.mu.Lock()
	e.lastSyncAt = &now
	if e.state == "syncing" {
		e.state = "idle"
		e.lastError = ""
	}
	e.mu.Unlock()
	e.emitStatus(ctx)
	return nil
}

func verifyMigrationPointer(ptr MailboxMigrationPointer, meta *domain.SyncSpaceMeta, grp *domain.SyncSpaceGroup) bool {
	if meta == nil || ptr.SpaceID != meta.SpaceID || strings.TrimSpace(ptr.NewURL) == "" || ptr.SignerPubKey == "" || ptr.Signature == "" {
		return false
	}
	authorized := ptr.SignerPubKey == meta.SpacePubKey
	if !authorized && grp != nil {
		for _, m := range grp.Members {
			if m.Role == domain.SyncRoleDesktopAdmin && m.PubKey == ptr.SignerPubKey {
				if ptr.SignerHostID == "" || m.HostID == ptr.SignerHostID {
					authorized = true
					break
				}
			}
		}
	}
	if !authorized {
		return false
	}
	pubB, err := connectproto.DecodeB64(ptr.SignerPubKey)
	if err != nil || len(pubB) != ed25519.PublicKeySize {
		return false
	}
	sigB, err := connectproto.DecodeB64(ptr.Signature)
	if err != nil || len(sigB) != ed25519.SignatureSize {
		return false
	}
	signMsg := fmt.Sprintf("mailbox_migrated|%s|%s|%s|%s", ptr.SpaceID, ptr.NewKind, ptr.NewURL, ptr.MigratedAt.Format(time.RFC3339Nano))
	return ed25519.Verify(ed25519.PublicKey(pubB), []byte(signMsg), sigB)
}

func (e *Engine) refreshGroup(ctx context.Context) error {
	e.mu.RLock()
	mb := e.mb
	cur := e.group
	curETag := e.groupETag
	hostID := e.hostID
	hostXPriv := e.hostXPriv
	meta := *e.meta
	e.mu.RUnlock()

	if cg, ok := mb.(mailbox.ConditionalGetter); ok && cur != nil && curETag != "" {
		raw, etag, notModified, err := cg.GetIfModified(ctx, "group.json", curETag)
		if err != nil {
			return err
		}
		if notModified {
			e.mu.Lock()
			e.lastGroupCheckAt = e.nowFn()
			e.groupCheckNeeded = false
			e.mu.Unlock()
			return nil
		}
		var g domain.SyncSpaceGroup
		if err := json.Unmarshal(raw, &g); err != nil {
			return err
		}
		return e.applyFetchedGroup(ctx, mb, cur, hostID, hostXPriv, meta, &g, etag)
	}

	grp, etag, err := e.fetchGroupFrom(ctx, mb)
	if err != nil {
		return err
	}
	return e.applyFetchedGroup(ctx, mb, cur, hostID, hostXPriv, meta, grp, etag)
}

func (e *Engine) applyFetchedGroup(ctx context.Context, mb mailbox.SyncMailbox, cur *domain.SyncSpaceGroup, hostID string, hostXPriv *ecdh.PrivateKey, meta domain.SyncSpaceMeta, grp *domain.SyncSpaceGroup, etag string) error {
	e.mu.Lock()
	e.lastGroupCheckAt = e.nowFn()
	e.groupCheckNeeded = false
	e.mu.Unlock()

	// Always verify signature/authority BEFORE any same-epoch shortcut (P1-7).
	if err := validateFetchedGroupAgainstLocal(meta, cur, *grp); err != nil {
		return err
	}
	if cur != nil && grp.Epoch == cur.Epoch {
		stillMember := false
		for _, m := range grp.Members {
			if m.HostID == hostID {
				stillMember = true
				break
			}
		}
		if !stillMember {
			errMsg := "本机已被移出同步空间，请重新配对或使用 24 词口令恢复"
			e.mu.Lock()
			e.state = "error"
			e.lastError = errMsg
			e.mu.Unlock()
			e.store.SetSyncRecorder("", nil)
			e.emitStatus(ctx)
			return fmt.Errorf("%w: %s", mailbox.ErrForbidden, errMsg)
		}
		if etag != "" {
			e.mu.Lock()
			e.groupETag = etag
			e.mu.Unlock()
		}
		return nil
	}
	if grp.ProtocolMajor > domain.SyncProtocolMajor {
		errMsg := fmt.Sprintf("空间协议版本 v%d 高于当前客户端支持版本，请升级 StarHelm", grp.ProtocolMajor)
		e.mu.Lock()
		e.state = "upgrade_required"
		e.lastError = errMsg
		e.mu.Unlock()
		return errors.New(errMsg)
	}

	isMember := false
	for _, m := range grp.Members {
		if m.HostID == hostID {
			isMember = true
			break
		}
	}
	if !isMember {
		errMsg := "本机已被移出同步空间，请重新配对或使用 24 词口令恢复"
		e.mu.Lock()
		e.state = "error"
		e.lastError = errMsg
		e.group = grp
		e.groupETag = etag
		e.mu.Unlock()
		e.store.SetSyncRecorder("", nil)
		e.emitStatus(ctx)
		return fmt.Errorf("%w: %s", mailbox.ErrForbidden, errMsg)
	}

	// If epoch advanced, UnwrapEpochKey MUST succeed before mutating e.group / e.meta (P1-7).
	var newEK []byte
	var newSub *EpochSubkeys
	epochAdvanced := grp.Epoch > meta.GroupEpoch
	if w, ok := grp.WrappedEpochKeys[hostID]; ok && hostXPriv != nil {
		ek, uErr := UnwrapEpochKey(w, hostXPriv, meta.SpaceID, grp.Epoch)
		if uErr != nil || len(ek) != 32 {
			if epochAdvanced {
				if uErr != nil {
					return fmt.Errorf("sync: unwrap epoch %d key failed: %w", grp.Epoch, uErr)
				}
				return fmt.Errorf("sync: unwrapped epoch %d key has invalid length %d", grp.Epoch, len(ek))
			}
		} else {
			sub, sErr := DeriveEpochSubkeys(ek, meta.SpaceID, grp.Epoch)
			if sErr != nil {
				if epochAdvanced {
					return fmt.Errorf("sync: derive epoch %d subkeys failed: %w", grp.Epoch, sErr)
				}
			} else {
				newEK = ek
				newSub = sub
			}
		}
	} else if epochAdvanced {
		return fmt.Errorf("sync: missing wrapped epoch %d key for host %s", grp.Epoch, hostID)
	}

	// Commit verified state atomically and persist meta copy AFTER releasing e.mu.
	var metaToSave *domain.SyncSpaceMeta
	var newLM *LeaseManager
	keyRotated := false
	e.mu.Lock()
	metaDirty := e.meta != nil && (e.meta.LastGroup == nil || grp.Epoch > e.meta.GroupEpoch)
	if len(newEK) == 32 && newSub != nil {
		keyRotated = len(e.epochKey) == 32 && !bytes.Equal(e.epochKey, newEK)
		e.epochKey = newEK
		e.subkeys = newSub
		if e.meta != nil {
			e.meta.GroupEpoch = grp.Epoch
			e.meta.EpochKeyB64 = connectproto.EncodeB64(newEK)
		}
		newLM = e.newLeaseManager(mb, meta.SpaceID, grp.Epoch, e.hostID, e.hostName, newSub, e.clock)
		e.leases = newLM
		metaDirty = true
	}
	e.group = grp
	e.groupETag = etag
	e.resetHostListCachesLocked()
	if metaDirty && e.meta != nil {
		e.meta.GroupEpoch = grp.Epoch
		e.meta.LastGroup = cloneGroupPtr(grp)
		e.meta.UpdatedAt = e.nowFn().UTC()
		cp := *e.meta
		metaToSave = &cp
	}
	e.mu.Unlock()

	if metaToSave != nil {
		_ = e.store.SaveSyncSpaceMeta(ctx, *metaToSave)
	}
	if newLM != nil {
		e.migrateHeldLeases(ctx, newLM, keyRotated, mb)
	}
	e.emitMembersChanged(ctx)
	return nil
}

func (e *Engine) fetchGroupFrom(ctx context.Context, mb mailbox.SyncMailbox) (*domain.SyncSpaceGroup, string, error) {
	raw, etag, err := mb.Get(ctx, "group.json")
	if err != nil {
		return nil, "", err
	}
	var g domain.SyncSpaceGroup
	if err := json.Unmarshal(raw, &g); err != nil {
		return nil, "", err
	}
	return &g, etag, nil
}

func parseSnapshotKey(objKey string) (genKey string, partIdx int, totalParts int, hasTotal bool) {
	base := strings.TrimSuffix(objKey, ".enc")
	if idx := strings.LastIndex(base, "_p"); idx > 0 {
		suffix := base[idx+2:]
		if ofIdx := strings.Index(suffix, "of"); ofIdx > 0 {
			pStr := suffix[:ofIdx]
			tStr := suffix[ofIdx+2:]
			pVal, pErr := strconv.Atoi(pStr)
			tVal, tErr := strconv.Atoi(tStr)
			if pErr == nil && tErr == nil && pVal >= 0 && tVal > 0 && pVal < tVal {
				return base[:idx], pVal, tVal, true
			}
		}
		allDigits := len(suffix) > 0
		for i := 0; i < len(suffix); i++ {
			if suffix[i] < '0' || suffix[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			pVal, _ := strconv.Atoi(suffix)
			return base[:idx], pVal, 0, false
		}
	}
	return base, 0, 1, false
}

func snapshotGenerationKey(objKey string) string {
	gen, _, _, _ := parseSnapshotKey(objKey)
	return gen
}

// selectLatestCompleteSnapshotGen groups snapshot keys by generation, discards incomplete multi-part
// generations (where keys encode `_pNNNofMMM` and any part `0..MMM-1` is missing), and returns the
// newest complete generation key, its ordered part keys, and the canonical latest key.
// Legacy keys without `ofMMM` (single-part `snap_<hlc>.enc` or legacy `_p000.enc`) are treated as complete.
func selectLatestCompleteSnapshotGen(snapKeys []string) (latestGen string, latestParts []string, latestKey string) {
	if len(snapKeys) == 0 {
		return "", nil, ""
	}
	type partInfo struct {
		key        string
		partIdx    int
		totalParts int
		hasTotal   bool
	}
	byGen := make(map[string][]partInfo)
	var genOrder []string
	for _, sk := range snapKeys {
		gen, pIdx, tot, hasTot := parseSnapshotKey(sk)
		if _, exists := byGen[gen]; !exists {
			genOrder = append(genOrder, gen)
		}
		byGen[gen] = append(byGen[gen], partInfo{
			key:        sk,
			partIdx:    pIdx,
			totalParts: tot,
			hasTotal:   hasTot,
		})
	}
	sort.Strings(genOrder)
	for i := len(genOrder) - 1; i >= 0; i-- {
		gen := genOrder[i]
		items := byGen[gen]
		hasDeclaredTotal := false
		expectedTotal := 0
		consistent := true
		present := make(map[int]bool, len(items))
		for _, it := range items {
			if it.hasTotal {
				hasDeclaredTotal = true
				if expectedTotal == 0 {
					expectedTotal = it.totalParts
				} else if it.totalParts != expectedTotal {
					consistent = false
					break
				}
				present[it.partIdx] = true
			}
		}
		if hasDeclaredTotal {
			if !consistent || expectedTotal <= 0 || len(present) != expectedTotal {
				continue
			}
			complete := true
			for p := 0; p < expectedTotal; p++ {
				if !present[p] {
					complete = false
					break
				}
			}
			if !complete {
				continue
			}
		}
		sort.Slice(items, func(a, b int) bool {
			if items[a].partIdx != items[b].partIdx {
				return items[a].partIdx < items[b].partIdx
			}
			return items[a].key < items[b].key
		})
		parts := make([]string, len(items))
		for j, it := range items {
			parts[j] = it.key
		}
		return gen, parts, parts[len(parts)-1]
	}
	return "", nil, ""
}

func extractSnapshotTimeMs(snapKey string) (int64, bool) {
	base := filepath.Base(snapKey)
	base = strings.TrimSuffix(base, ".enc")
	if !strings.HasPrefix(base, "snap_") {
		return 0, false
	}
	hlcStr := strings.TrimPrefix(base, "snap_")
	if idx := strings.LastIndex(hlcStr, "_p"); idx > 0 {
		hlcStr = hlcStr[:idx]
	}
	parsed, err := ParseHLC(hlcStr)
	if err != nil || parsed.PhysicalMs <= 0 {
		return 0, false
	}
	return parsed.PhysicalMs, true
}

func extractOpChunkTimeMs(opKey string) (int64, bool) {
	const (
		minEpochMs uint64 = 946684800000  // 2000-01-01T00:00:00Z
		maxEpochMs uint64 = 4102444800000 // 2100-01-01T00:00:00Z
	)
	base := filepath.Base(opKey)
	base = strings.TrimSuffix(base, ".enc")
	parts := strings.SplitN(base, "_", 2)
	if len(parts) == 0 || len(parts[0]) == 0 {
		return 0, false
	}
	token := parts[0]
	if v, err := strconv.ParseUint(token, 16, 64); err == nil && v >= minEpochMs && v <= maxEpochMs {
		return int64(v), true
	}
	if v, err := strconv.ParseUint(token, 10, 64); err == nil && v >= minEpochMs && v <= maxEpochMs {
		return int64(v), true
	}
	return 0, false
}

func (e *Engine) resetHostListCachesLocked() {
	e.hostsListETag = ""
	e.peerOpsETag = make(map[string]string)
	e.peerSnapETag = make(map[string]string)
	e.pendingWakeHosts = make(map[string]bool)
	e.pendingWakeSnapshots = make(map[string]bool)
	e.lastFullHostDiscover = time.Time{}
	e.groupJustChanged = true
}

type chunkFetchResult struct {
	env *OpChunkEnvelope
	err error
}

func (e *Engine) fetchAndDecryptChunk(ctx context.Context, mb mailbox.SyncMailbox, spaceID string, epoch int, hostID, objKey string, opsKey []byte) (*OpChunkEnvelope, error) {
	raw, _, err := mb.Get(ctx, objKey)
	if err != nil {
		if errors.Is(err, mailbox.ErrNotFound) {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %v", errTransientMailbox, err)
	}
	env, err := e.decryptChunkAnySameKeyEpoch(opsKey, spaceID, epoch, hostID, objKey, raw)
	if err != nil {
		return nil, err
	}
	if env.ProtocolMajor > domain.SyncProtocolMajor {
		e.mu.Lock()
		e.state = "upgrade_required"
		e.lastError = fmt.Sprintf("收到主机 %s 的 v%d 同步分片，请升级 StarHelm", hostID, env.ProtocolMajor)
		e.mu.Unlock()
		return nil, errors.New("upgrade_required")
	}
	return env, nil
}

func (e *Engine) fetchChunksParallel(ctx context.Context, mb mailbox.SyncMailbox, spaceID string, epoch int, hostID string, keys []string, opsKey []byte, maxWorkers int) []chunkFetchResult {
	n := len(keys)
	results := make([]chunkFetchResult, n)
	if n == 0 {
		return results
	}
	if n == 1 || maxWorkers <= 1 {
		for i, k := range keys {
			env, err := e.fetchAndDecryptChunk(ctx, mb, spaceID, epoch, hostID, k, opsKey)
			results[i] = chunkFetchResult{env: env, err: err}
		}
		return results
	}
	workers := maxWorkers
	if workers > n {
		workers = n
	}
	var nextIdx atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for {
				idx := int(nextIdx.Add(1) - 1)
				if idx >= n {
					return
				}
				env, err := e.fetchAndDecryptChunk(ctx, mb, spaceID, epoch, hostID, keys[idx], opsKey)
				results[idx] = chunkFetchResult{env: env, err: err}
			}
		}()
	}
	wg.Wait()
	return results
}

func (e *Engine) applyFetchedChunksInOrder(
	ctx context.Context,
	hid string,
	keys []string,
	results []chunkFetchResult,
	isSnapshot bool,
	lastChunkPtr *string,
) (store.RemoteSyncChangeSummary, bool, error) {
	var totalSummary store.RemoteSyncChangeSummary
	const maxRecoverableForwardDriftMs = int64(24 * time.Hour / time.Millisecond)
	wallMs := e.nowFn().UTC().UnixMilli()

	var batchOps []domain.SyncOp
	batchLastKey := ""
	hasBatch := false

	flushBatch := func() bool {
		if !hasBatch {
			return true
		}
		if len(batchOps) > 0 {
			summary, aErr := e.store.ApplyRemoteSyncOpsBatchDetailed(ctx, batchOps)
			totalSummary.Merge(summary)
			if aErr != nil {
				return false
			}
		}
		if !isSnapshot && lastChunkPtr != nil && batchLastKey != "" {
			*lastChunkPtr = batchLastKey
		}
		batchOps = batchOps[:0]
		batchLastKey = ""
		hasBatch = false
		return true
	}

	allOK := true
	for i, objKey := range keys {
		res := results[i]
		if res.err != nil {
			if !flushBatch() {
				allOK = false
				break
			}
			if strings.Contains(res.err.Error(), "upgrade_required") {
				return totalSummary, false, res.err
			}
			if !isSnapshot && errors.Is(res.err, mailbox.ErrNotFound) {
				// Chunk was GC'd between List and Get; skip only missing objects.
				continue
			}
			if !isSnapshot && !errors.Is(res.err, errTransientMailbox) {
				// Non-transient chunk error (e.g. decrypt failure before epoch rotation): force group refresh on next sync.
				e.mu.Lock()
				e.groupCheckNeeded = true
				e.mu.Unlock()
			}
			allOK = false
			// Stop advancing cursor on transient transport, decrypt, or snapshot failures so this chunk is retried next sync.
			break
		}

		validOps := make([]domain.SyncOp, 0, len(res.env.Ops))
		driftedCount := 0
		for _, op := range res.env.Ops {
			drift, hErr := e.clock.Receive(op.HLC)
			if hErr != nil {
				continue
			}
			if drift {
				if parsed, pErr := ParseHLC(op.HLC); pErr == nil && parsed.PhysicalMs-wallMs > maxRecoverableForwardDriftMs {
					log.Printf("sync: quarantine corrupt far-future op %s from host %s in %s (hlc=%s, ahead_ms=%d)", op.OpID, hid, objKey, op.HLC, parsed.PhysicalMs-wallMs)
					continue
				}
				driftedCount++
				continue
			}
			validOps = append(validOps, op)
		}

		if driftedCount > 0 {
			// Flush preceding clean chunks first so their cursor advancement is preserved,
			// then apply this chunk's non-drifted ops without advancing cursor past objKey.
			if !flushBatch() {
				allOK = false
				break
			}
			if len(validOps) > 0 {
				summary, _ := e.store.ApplyRemoteSyncOpsBatchDetailed(ctx, validOps)
				totalSummary.Merge(summary)
			}
			allOK = false
			break
		}

		batchOps = append(batchOps, validOps...)
		batchLastKey = objKey
		hasBatch = true
		if len(batchOps) >= coalescedApplyBatchLimit {
			if !flushBatch() {
				allOK = false
				break
			}
		}
	}

	if allOK && !flushBatch() {
		allOK = false
	}
	return totalSummary, allOK, nil
}

func (e *Engine) applyPeerHostChunks(
	ctx context.Context,
	mb mailbox.SyncMailbox,
	spaceID string,
	epoch int,
	hid string,
	opsKey []byte,
	cursor *domain.SyncCursor,
	snapKeys []string,
	opKeys []string,
) (store.RemoteSyncChangeSummary, bool, bool, error) {
	var totalSummary store.RemoteSyncChangeSummary
	snapOK := true
	opsOK := true

	// Apply ALL parts of the latest COMPLETE snapshot generation if newer than cursor.LastSnapshot.
	freshJoin := cursor.LastChunk == ""
	sort.Strings(snapKeys)
	if latestGen, latestGenParts, latestSnap := selectLatestCompleteSnapshotGen(snapKeys); latestGen != "" {
		cursorSnapGen := ""
		if cursor.LastSnapshot != "" {
			cursorSnapGen = snapshotGenerationKey(cursor.LastSnapshot)
		}
		if latestGen > cursorSnapGen {
			snapResults := e.fetchChunksParallel(ctx, mb, spaceID, epoch, hid, latestGenParts, opsKey, pullChunkWorkers)
			chunkSummary, ok, fatalErr := e.applyFetchedChunksInOrder(ctx, hid, latestGenParts, snapResults, true, nil)
			totalSummary.Merge(chunkSummary)
			if fatalErr != nil {
				return totalSummary, false, false, fatalErr
			}
			if ok {
				cursor.LastSnapshot = latestSnap
			} else {
				snapOK = false
			}
		}
	}

	// On fresh join (cursor.LastChunk == ""), skip op chunks whose timestamp prefix predates
	// the applied snapshot minus 5 minutes of clock skew margin (P2-19).
	var freshSnapCutoffMs int64
	if freshJoin && cursor.LastSnapshot != "" {
		if snapMs, ok := extractSnapshotTimeMs(cursor.LastSnapshot); ok {
			freshSnapCutoffMs = snapMs - int64(5*time.Minute/time.Millisecond)
		}
	}

	// Apply incremental op chunks strictly after cursor.LastChunk.
	sort.Strings(opKeys)
	var pendingOpKeys []string
	for _, opKey := range opKeys {
		if opKey <= cursor.LastChunk {
			continue
		}
		if freshSnapCutoffMs > 0 {
			if opMs, ok := extractOpChunkTimeMs(opKey); ok && opMs < freshSnapCutoffMs {
				cursor.LastChunk = opKey
				continue
			}
		}
		pendingOpKeys = append(pendingOpKeys, opKey)
	}
	if len(pendingOpKeys) > 0 {
		opResults := e.fetchChunksParallel(ctx, mb, spaceID, epoch, hid, pendingOpKeys, opsKey, pullChunkWorkers)
		chunkSummary, ok, fatalErr := e.applyFetchedChunksInOrder(ctx, hid, pendingOpKeys, opResults, false, &cursor.LastChunk)
		totalSummary.Merge(chunkSummary)
		if fatalErr != nil {
			return totalSummary, snapOK, false, fatalErr
		}
		if !ok {
			opsOK = false
		}
	}
	return totalSummary, snapOK, opsOK, nil
}

func deleteKeysParallel(ctx context.Context, mb mailbox.SyncMailbox, keys []string, maxWorkers int) {
	n := len(keys)
	if n == 0 {
		return
	}
	if n == 1 || maxWorkers <= 1 {
		for _, k := range keys {
			if ctx.Err() != nil {
				return
			}
			_ = mb.Delete(ctx, k, "")
		}
		return
	}
	workers := maxWorkers
	if workers > n {
		workers = n
	}
	var nextIdx atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for {
				if ctx.Err() != nil {
					return
				}
				idx := int(nextIdx.Add(1) - 1)
				if idx >= n {
					return
				}
				_ = mb.Delete(ctx, keys[idx], "")
			}
		}()
	}
	wg.Wait()
}

func (e *Engine) pullRemoteHosts(ctx context.Context) (store.RemoteSyncChangeSummary, error) {
	var totalSummary store.RemoteSyncChangeSummary
	e.mu.Lock()
	mb := e.mb
	meta := *e.meta
	sub := e.subkeys
	selfHostID := e.hostID
	prevListETag := e.hostsListETag
	lastFullDiscover := e.lastFullHostDiscover
	groupJustChanged := e.groupJustChanged
	wsConnected := e.wsConnected
	wokenPeersMap := e.pendingWakeHosts
	wokenSnaps := e.pendingWakeSnapshots
	if len(wokenPeersMap) > 0 {
		e.pendingWakeHosts = make(map[string]bool)
	}
	if len(wokenSnaps) > 0 {
		e.pendingWakeSnapshots = make(map[string]bool)
	}
	var knownPeers []string
	peerIsMobile := map[string]bool{}
	seenPeer := map[string]bool{}
	if e.group != nil {
		for _, m := range e.group.Members {
			hid := strings.TrimSpace(m.HostID)
			if hid == "" || hid == selfHostID || seenPeer[hid] {
				continue
			}
			seenPeer[hid] = true
			knownPeers = append(knownPeers, hid)
			if m.Role == domain.SyncRoleMobileClient {
				peerIsMobile[hid] = true
			}
		}
	}
	for hid := range e.peers {
		if hid != "" && hid != selfHostID && !seenPeer[hid] {
			seenPeer[hid] = true
			knownPeers = append(knownPeers, hid)
		}
	}
	e.mu.Unlock()
	sort.Strings(knownPeers)

	var wokenPeers []string
	for hid := range wokenPeersMap {
		hid = strings.TrimSpace(hid)
		if hid != "" && hid != selfHostID {
			wokenPeers = append(wokenPeers, hid)
		}
	}
	sort.Strings(wokenPeers)

	il, hasIL := mb.(mailbox.IncrementalLister)
	now := e.nowFn()
	// Wave-42:
	// Case A (Targeted WS-Wake Fast Path): list ONLY the woken peer(s)' ops/ (plus snapshots/ only when
	// woken for snapshots or when cursor.LastChunk is empty) for <350ms latency with 1 HTTP request.
	// Case B (WS-Connected Periodic Fallback Poll): when wsConnected && len(wokenPeers) == 0, fall straight
	// through to the single ListWithOptions("hosts/", "", prevListETag) request (0-byte 304 when idle).
	// Case C (WS-Disconnected Incremental Per-Peer Poll): preserve parallel per-peer ?after= listing within
	// fullHostDiscoverInterval when WS is disconnected.
	targetedWake := hasIL && len(wokenPeers) > 0 && !groupJustChanged && !lastFullDiscover.IsZero()
	legacyPerPeer := hasIL && !targetedWake && !wsConnected && len(knownPeers) > 0 && !lastFullDiscover.IsZero() && now.Sub(lastFullDiscover) < fullHostDiscoverInterval && !groupJustChanged

	if targetedWake || legacyPerPeer {
		targetPeers := knownPeers
		if targetedWake {
			targetPeers = wokenPeers
		}
		type peerListTaskResult struct {
			hid           string
			cursor        *domain.SyncCursor
			origLastChunk string
			opsObjs       []mailbox.MailboxObject
			newOpsETag    string
			opsNotMod     bool
			snapObjs      []mailbox.MailboxObject
			newSnapETag   string
			snapNotMod    bool
			err           error
		}
		peerResults := make([]peerListTaskResult, len(targetPeers))
		const maxPeerListWorkers = 6
		workers := len(targetPeers)
		if workers > maxPeerListWorkers {
			workers = maxPeerListWorkers
		}
		listCtx, listCancel := context.WithCancel(ctx)
		defer listCancel()

		runPeerList := func(idx int) {
			hid := targetPeers[idx]
			res := peerListTaskResult{hid: hid, snapNotMod: true}
			cursor, _ := e.store.GetSyncCursor(listCtx, hid)
			if cursor == nil {
				cursor = &domain.SyncCursor{HostID: hid}
			}
			res.cursor = cursor
			res.origLastChunk = cursor.LastChunk

			nowPeer := e.nowFn()
			e.mu.Lock()
			prevOpsETag := e.peerOpsETag[hid]
			prevSnapETag := e.peerSnapETag[hid]
			if curPeer, ok := e.peers[hid]; ok {
				curPeer.Online = nowPeer.Sub(curPeer.LastHeartbeat) <= peerOnlineWindow
				e.peers[hid] = curPeer
			}
			e.mu.Unlock()

			opsPrefix := fmt.Sprintf("hosts/%s/ops/", hid)
			opsObjs, newOpsETag, opsNotMod, lErr := il.ListWithOptions(listCtx, opsPrefix, cursor.LastChunk, prevOpsETag)
			if lErr != nil {
				res.err = lErr
				peerResults[idx] = res
				listCancel()
				return
			}
			res.opsObjs = opsObjs
			res.newOpsETag = newOpsETag
			res.opsNotMod = opsNotMod

			shouldListSnaps := !peerIsMobile[hid] && (!targetedWake || wokenSnaps[hid] || cursor.LastChunk == "")
			if shouldListSnaps {
				snapPrefix := fmt.Sprintf("hosts/%s/snapshots/", hid)
				snapObjs, newSnapETag, snapNotMod, sErr := il.ListWithOptions(listCtx, snapPrefix, "", prevSnapETag)
				if sErr != nil {
					res.err = sErr
					peerResults[idx] = res
					listCancel()
					return
				}
				res.snapObjs = snapObjs
				res.newSnapETag = newSnapETag
				res.snapNotMod = snapNotMod
			}
			peerResults[idx] = res
		}

		if workers <= 1 {
			for i := range targetPeers {
				runPeerList(i)
				if peerResults[i].err != nil {
					break
				}
			}
		} else {
			jobs := make(chan int, len(targetPeers))
			for i := range targetPeers {
				jobs <- i
			}
			close(jobs)
			var wg sync.WaitGroup
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for idx := range jobs {
						if listCtx.Err() != nil {
							return
						}
						runPeerList(idx)
					}
				}()
			}
			wg.Wait()
		}

		// Apply fetched peer listings in deterministic sorted peer order.
		// Track woken peers that finished cleanly so any early error or partial chunk failure
		// re-queues incomplete peers (and their snapshot wake flags) instead of silently dropping them.
		completedPeers := make(map[string]bool, len(wokenPeers))
		failedSnaps := make(map[string]bool)
		requeueIncompleteWoken := func() {
			if !targetedWake || len(wokenPeers) == 0 {
				return
			}
			var incomplete []string
			for _, hid := range wokenPeers {
				if !completedPeers[hid] {
					incomplete = append(incomplete, hid)
				}
			}
			if len(incomplete) == 0 {
				return
			}
			e.mu.Lock()
			if e.pendingWakeHosts == nil {
				e.pendingWakeHosts = make(map[string]bool)
			}
			for _, hid := range incomplete {
				e.pendingWakeHosts[hid] = true
				if wokenSnaps[hid] || failedSnaps[hid] {
					if e.pendingWakeSnapshots == nil {
						e.pendingWakeSnapshots = make(map[string]bool)
					}
					e.pendingWakeSnapshots[hid] = true
				}
			}
			e.mu.Unlock()
		}

		for i := range peerResults {
			pr := &peerResults[i]
			if pr.err != nil {
				requeueIncompleteWoken()
				return totalSummary, pr.err
			}
			if pr.cursor == nil {
				continue
			}
			if pr.opsNotMod && pr.snapNotMod {
				// Both per-host listings returned 304 Not Modified: skip in O(1) / 0 bytes.
				completedPeers[pr.hid] = true
				continue
			}
			hid := pr.hid
			opsPrefix := fmt.Sprintf("hosts/%s/ops/", hid)
			snapPrefix := fmt.Sprintf("hosts/%s/snapshots/", hid)

			var snapKeys []string
			var newestPeerObjTime time.Time
			if !pr.snapNotMod {
				for _, o := range pr.snapObjs {
					if strings.HasPrefix(o.Key, snapPrefix) && len(o.Key) > len(snapPrefix) {
						snapKeys = append(snapKeys, o.Key)
						if o.ModTime.After(newestPeerObjTime) {
							newestPeerObjTime = o.ModTime.UTC()
						}
					}
				}
			}
			var opKeys []string
			if !pr.opsNotMod {
				for _, o := range pr.opsObjs {
					if strings.HasPrefix(o.Key, opsPrefix) && len(o.Key) > len(opsPrefix) {
						opKeys = append(opKeys, o.Key)
						if o.ModTime.After(newestPeerObjTime) {
							newestPeerObjTime = o.ModTime.UTC()
						}
					}
				}
			}

			hostSummary, snapOK, opsOK, fatalErr := e.applyPeerHostChunks(ctx, mb, meta.SpaceID, meta.GroupEpoch, hid, sub.OpsKey, pr.cursor, snapKeys, opKeys)
			totalSummary.Merge(hostSummary)
			if fatalErr != nil {
				requeueIncompleteWoken()
				return totalSummary, fatalErr
			}

			nowTouch := e.nowFn().UTC()
			if newestPeerObjTime.After(nowTouch) {
				newestPeerObjTime = nowTouch
			}
			e.mu.Lock()
			if curPeer, ok := e.peers[hid]; ok && !newestPeerObjTime.IsZero() && newestPeerObjTime.After(curPeer.LastHeartbeat) {
				curPeer.LastHeartbeat = newestPeerObjTime
				curPeer.Online = nowTouch.Sub(curPeer.LastHeartbeat) <= peerOnlineWindow
				e.peers[hid] = curPeer
			}
			if e.peerSnapETag == nil {
				e.peerSnapETag = make(map[string]string)
			}
			if e.peerOpsETag == nil {
				e.peerOpsETag = make(map[string]string)
			}
			if !pr.snapNotMod {
				if snapOK {
					e.peerSnapETag[hid] = pr.newSnapETag
				} else {
					e.peerSnapETag[hid] = ""
				}
			}
			if !pr.opsNotMod {
				if opsOK && pr.cursor.LastChunk == pr.origLastChunk {
					e.peerOpsETag[hid] = pr.newOpsETag
				} else {
					// Either chunk application failed or cursor.LastChunk advanced (changing the ?after= query).
					e.peerOpsETag[hid] = ""
				}
			}
			e.mu.Unlock()

			pr.cursor.LastSeenAt = e.nowFn().UTC()
			_ = e.store.SaveSyncCursor(ctx, *pr.cursor)

			if !snapOK {
				failedSnaps[hid] = true
			}
			if snapOK && opsOK {
				completedPeers[hid] = true
			}
		}
		requeueIncompleteWoken()
		return totalSummary, nil
	}

	var objs []mailbox.MailboxObject
	var err error
	var newListETag string
	if hasIL {
		var notModified bool
		objs, newListETag, notModified, err = il.ListWithOptions(ctx, "hosts/", "", prevListETag)
		if err != nil {
			return totalSummary, err
		}
		if notModified {
			nowPeer := e.nowFn()
			e.mu.Lock()
			e.lastFullHostDiscover = nowPeer
			e.groupJustChanged = false
			for hid, curPeer := range e.peers {
				curPeer.Online = nowPeer.Sub(curPeer.LastHeartbeat) <= peerOnlineWindow
				e.peers[hid] = curPeer
			}
			e.mu.Unlock()
			return totalSummary, nil
		}
	} else {
		objs, err = mb.List(ctx, "hosts/")
		if err != nil {
			return totalSummary, err
		}
	}
	allHostsComplete := true

	// Partition objects by hostId.
	type hostFiles struct {
		profile      string
		profileStamp string
		snapshots    []string
		ops          []string
	}
	byHost := map[string]*hostFiles{}
	for _, o := range objs {
		parts := strings.Split(o.Key, "/")
		if len(parts) < 3 || parts[0] != "hosts" {
			continue
		}
		hid := parts[1]
		if hid == "" || hid == selfHostID {
			continue
		}
		hf := byHost[hid]
		if hf == nil {
			hf = &hostFiles{}
			byHost[hid] = hf
		}
		switch {
		case parts[2] == "profile.enc":
			hf.profile = o.Key
			hf.profileStamp = o.ETag + "|" + strconv.FormatInt(o.ModTime.UnixNano(), 10) + "|" + strconv.FormatInt(o.Size, 10)
		case parts[2] == "snapshots" && len(parts) >= 4:
			hf.snapshots = append(hf.snapshots, o.Key)
		case parts[2] == "ops" && len(parts) >= 4:
			hf.ops = append(hf.ops, o.Key)
		}
	}

	hostIDs := make([]string, 0, len(byHost))
	for hid := range byHost {
		hostIDs = append(hostIDs, hid)
	}
	sort.Strings(hostIDs)

	for _, hid := range hostIDs {
		hf := byHost[hid]
		if hf.profile != "" {
			e.mu.RLock()
			prevStamp := e.peerProfileETags[hid]
			_, hasPeer := e.peers[hid]
			e.mu.RUnlock()
			if prevStamp != hf.profileStamp || !hasPeer {
				if raw, _, gErr := mb.Get(ctx, hf.profile); gErr == nil {
					if pt, dErr := e.decryptObjectAnySameKeyEpoch("ops", sub.OpsKey, meta.SpaceID, meta.GroupEpoch, hid, hf.profile, raw); dErr == nil {
						var prof domain.SyncPeerProfile
						if json.Unmarshal(pt, &prof) == nil {
							prof.Online = e.nowFn().Sub(prof.LastHeartbeat) <= peerOnlineWindow
							e.mu.Lock()
							e.peers[hid] = prof
							e.peerProfileETags[hid] = hf.profileStamp
							e.mu.Unlock()
						}
					}
				}
			} else {
				// Refresh online freshness inside a single lock section so concurrent RefreshPeerProfiles updates are never clobbered.
				nowPeer := e.nowFn()
				e.mu.Lock()
				if curPeer, ok := e.peers[hid]; ok {
					curPeer.Online = nowPeer.Sub(curPeer.LastHeartbeat) <= peerOnlineWindow
					e.peers[hid] = curPeer
				}
				e.mu.Unlock()
			}
		}

		cursor, _ := e.store.GetSyncCursor(ctx, hid)
		if cursor == nil {
			cursor = &domain.SyncCursor{HostID: hid}
		}

		hostSummary, snapOK, opsOK, fatalErr := e.applyPeerHostChunks(ctx, mb, meta.SpaceID, meta.GroupEpoch, hid, sub.OpsKey, cursor, hf.snapshots, hf.ops)
		totalSummary.Merge(hostSummary)
		if fatalErr != nil {
			return totalSummary, fatalErr
		}
		if !snapOK || !opsOK {
			allHostsComplete = false
		}

		cursor.LastSeenAt = e.nowFn().UTC()
		_ = e.store.SaveSyncCursor(ctx, *cursor)
	}
	e.mu.Lock()
	if allHostsComplete {
		if newListETag != "" {
			e.hostsListETag = newListETag
		}
		e.lastFullHostDiscover = e.nowFn()
		e.groupJustChanged = false
	} else {
		e.hostsListETag = ""
	}
	e.mu.Unlock()
	return totalSummary, nil
}

func (e *Engine) downloadAndApplyChunk(ctx context.Context, mb mailbox.SyncMailbox, spaceID string, epoch int, hostID, objKey string, opsKey []byte) (store.RemoteSyncChangeSummary, error) {
	var empty store.RemoteSyncChangeSummary
	env, err := e.fetchAndDecryptChunk(ctx, mb, spaceID, epoch, hostID, objKey, opsKey)
	if err != nil {
		return empty, err
	}
	const maxRecoverableForwardDriftMs = int64(24 * time.Hour / time.Millisecond)
	wallMs := e.nowFn().UTC().UnixMilli()
	validOps := make([]domain.SyncOp, 0, len(env.Ops))
	driftedCount := 0
	for _, op := range env.Ops {
		drift, hErr := e.clock.Receive(op.HLC)
		if hErr != nil {
			continue
		}
		if drift {
			if parsed, pErr := ParseHLC(op.HLC); pErr == nil && parsed.PhysicalMs-wallMs > maxRecoverableForwardDriftMs {
				log.Printf("sync: quarantine corrupt far-future op %s from host %s in %s (hlc=%s, ahead_ms=%d)", op.OpID, hostID, objKey, op.HLC, parsed.PhysicalMs-wallMs)
				continue
			}
			driftedCount++
			continue
		}
		validOps = append(validOps, op)
	}
	summary, aErr := e.store.ApplyRemoteSyncOpsBatchDetailed(ctx, validOps)
	if aErr != nil {
		return summary, fmt.Errorf("%w: apply batch %s: %v", errTransientMailbox, objKey, aErr)
	}
	if driftedCount > 0 {
		return summary, fmt.Errorf("%w: skipped %d ops due to forward clock drift in %s", errTransientMailbox, driftedCount, objKey)
	}
	return summary, nil
}

func (e *Engine) collectAllRemoteOps(ctx context.Context, mb mailbox.SyncMailbox, spaceID string, epoch int, epochKey []byte) ([]domain.SyncOp, error) {
	sub, err := DeriveEpochSubkeys(epochKey, spaceID, epoch)
	if err != nil {
		return nil, err
	}
	objs, err := mb.List(ctx, "hosts/")
	if err != nil {
		return nil, err
	}
	// Group per host so we only download each host's LATEST snapshot generation + ops (never obsolete historical snapshots).
	type hostKeys struct {
		snaps []string
		ops   []string
	}
	byHost := map[string]*hostKeys{}
	for _, o := range objs {
		parts := strings.Split(o.Key, "/")
		if len(parts) < 4 || parts[0] != "hosts" {
			continue
		}
		hk := byHost[parts[1]]
		if hk == nil {
			hk = &hostKeys{}
			byHost[parts[1]] = hk
		}
		if parts[2] == "snapshots" {
			hk.snaps = append(hk.snaps, o.Key)
		} else if parts[2] == "ops" {
			hk.ops = append(hk.ops, o.Key)
		}
	}
	var all []domain.SyncOp
	for hid, hk := range byHost {
		sort.Strings(hk.snaps)
		var keysToRead []string
		if _, latestParts, _ := selectLatestCompleteSnapshotGen(hk.snaps); len(latestParts) > 0 {
			keysToRead = append(keysToRead, latestParts...)
		}
		sort.Strings(hk.ops)
		keysToRead = append(keysToRead, hk.ops...)
		for _, k := range keysToRead {
			raw, _, gErr := mb.Get(ctx, k)
			if gErr != nil {
				continue
			}
			env, dErr := e.decryptChunkWithEpochKey(epochKey, sub.OpsAEAD, sub.OpsKey, spaceID, epoch, hid, k, raw)
			if dErr != nil {
				continue
			}
			all = append(all, env.Ops...)
		}
	}
	sort.Slice(all, func(i, j int) bool { return all[i].HLC < all[j].HLC })
	return all, nil
}

func (e *Engine) decryptChunkAnySameKeyEpoch(opsKey []byte, spaceID string, epoch int, hostID, objKey string, ct []byte) (*OpChunkEnvelope, error) {
	e.mu.RLock()
	ek := e.epochKey
	var curAEAD cipher.AEAD
	if e.subkeys != nil && bytes.Equal(e.subkeys.OpsKey, opsKey) {
		curAEAD = e.subkeys.OpsAEAD
	}
	e.mu.RUnlock()
	return e.decryptChunkWithEpochKey(ek, curAEAD, opsKey, spaceID, epoch, hostID, objKey, ct)
}

func (e *Engine) decryptChunkWithEpochKey(epochKey []byte, curAEAD cipher.AEAD, curOpsKey []byte, spaceID string, epoch int, hostID, objKey string, ct []byte) (*OpChunkEnvelope, error) {
	if env, err := e.decryptChunkWithAEAD(curAEAD, curOpsKey, spaceID, epoch, hostID, objKey, ct); err == nil {
		return env, nil
	}
	if len(epochKey) != 32 {
		return nil, errors.New("sync: decrypt chunk failed")
	}
	minEpoch := epoch - sameKeyEpochLookback
	if minEpoch < 1 {
		minEpoch = 1
	}
	for ep := epoch - 1; ep >= minEpoch; ep-- {
		sub, err := DeriveEpochSubkeys(epochKey, spaceID, ep)
		if err != nil {
			continue
		}
		if env, err := e.decryptChunkWithAEAD(sub.OpsAEAD, sub.OpsKey, spaceID, ep, hostID, objKey, ct); err == nil {
			return env, nil
		}
	}
	return nil, fmt.Errorf("sync: decrypt chunk %s failed at epoch %d", objKey, epoch)
}

func (e *Engine) encryptChunkWithAEAD(aead cipher.AEAD, opsKey []byte, spaceID string, epoch int, hostID, objKey string, env OpChunkEnvelope) ([]byte, error) {
	raw, err := json.Marshal(env)
	if err != nil {
		return nil, err
	}
	var gzBuf bytes.Buffer
	gz := chunkGzipWriterPool.Get().(*gzip.Writer)
	gz.Reset(&gzBuf)
	_, writeErr := gz.Write(raw)
	closeErr := gz.Close()
	gz.Reset(io.Discard)
	chunkGzipWriterPool.Put(gz)
	if writeErr != nil {
		return nil, writeErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if aead != nil {
		return EncryptObjectWithAEAD(aead, spaceID, epoch, hostID, objKey, gzBuf.Bytes())
	}
	return EncryptObject(opsKey, spaceID, epoch, hostID, objKey, gzBuf.Bytes())
}

func (e *Engine) encryptChunk(opsKey []byte, spaceID string, epoch int, hostID, objKey string, env OpChunkEnvelope) ([]byte, error) {
	var aead cipher.AEAD
	if e != nil {
		e.mu.RLock()
		if e.subkeys != nil && bytes.Equal(e.subkeys.OpsKey, opsKey) {
			aead = e.subkeys.OpsAEAD
		}
		e.mu.RUnlock()
	}
	return e.encryptChunkWithAEAD(aead, opsKey, spaceID, epoch, hostID, objKey, env)
}

func (e *Engine) decryptObjectAnySameKeyEpoch(keyKind string, curKey []byte, spaceID string, epoch int, hostID, objKey string, ct []byte) ([]byte, error) {
	e.mu.RLock()
	epochKey := e.epochKey
	var curAEAD cipher.AEAD
	if e.subkeys != nil {
		if keyKind == "blob" && bytes.Equal(e.subkeys.BlobKey, curKey) {
			curAEAD = e.subkeys.BlobAEAD
		} else if keyKind != "blob" && bytes.Equal(e.subkeys.OpsKey, curKey) {
			curAEAD = e.subkeys.OpsAEAD
		}
	}
	e.mu.RUnlock()

	if curAEAD != nil {
		if pt, err := DecryptObjectWithAEAD(curAEAD, spaceID, epoch, hostID, objKey, ct); err == nil {
			return pt, nil
		}
	} else if pt, err := DecryptObject(curKey, spaceID, epoch, hostID, objKey, ct); err == nil {
		return pt, nil
	}
	if len(epochKey) != 32 {
		return nil, fmt.Errorf("sync: decrypt %s failed", objKey)
	}
	minEpoch := epoch - sameKeyEpochLookback
	if minEpoch < 1 {
		minEpoch = 1
	}
	for ep := epoch - 1; ep >= minEpoch; ep-- {
		sub, err := DeriveEpochSubkeys(epochKey, spaceID, ep)
		if err != nil {
			continue
		}
		aead := sub.OpsAEAD
		k := sub.OpsKey
		if keyKind == "blob" {
			aead = sub.BlobAEAD
			k = sub.BlobKey
		}
		if aead != nil {
			if pt, err := DecryptObjectWithAEAD(aead, spaceID, ep, hostID, objKey, ct); err == nil {
				return pt, nil
			}
		} else if pt, err := DecryptObject(k, spaceID, ep, hostID, objKey, ct); err == nil {
			return pt, nil
		}
	}
	return nil, fmt.Errorf("sync: decrypt %s failed at epoch %d", objKey, epoch)
}

func (e *Engine) decryptChunkWithAEAD(aead cipher.AEAD, opsKey []byte, spaceID string, epoch int, hostID, objKey string, ct []byte) (*OpChunkEnvelope, error) {
	var (
		pt  []byte
		err error
	)
	if aead != nil {
		pt, err = DecryptObjectWithAEAD(aead, spaceID, epoch, hostID, objKey, ct)
	} else {
		pt, err = DecryptObject(opsKey, spaceID, epoch, hostID, objKey, ct)
	}
	if err != nil {
		return nil, err
	}
	var raw []byte
	if len(pt) >= 2 && pt[0] == 0x1f && pt[1] == 0x8b {
		gr, err := gzip.NewReader(bytes.NewReader(pt))
		if err != nil {
			return nil, err
		}
		defer gr.Close()
		raw, err = io.ReadAll(io.LimitReader(gr, 32*1024*1024))
		if err != nil {
			return nil, err
		}
	} else {
		raw = pt
	}
	var env OpChunkEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, err
	}
	return &env, nil
}

func (e *Engine) decryptChunk(opsKey []byte, spaceID string, epoch int, hostID, objKey string, ct []byte) (*OpChunkEnvelope, error) {
	return e.decryptChunkWithAEAD(nil, opsKey, spaceID, epoch, hostID, objKey, ct)
}

func (e *Engine) uploadSnapshot(ctx context.Context, ops []domain.SyncOp, isCompaction bool) error {
	e.mu.RLock()
	mb := e.mb
	if mb == nil || e.meta == nil || e.subkeys == nil || e.clock == nil {
		e.mu.RUnlock()
		return errors.New("sync: engine not initialized")
	}
	meta := *e.meta
	sub := e.subkeys
	hostID := e.hostID
	clk := e.clock
	e.mu.RUnlock()

	hlc := clk.Next()
	putPart := func(pCtx context.Context, objKey string, partOps []domain.SyncOp, partIdx, totalParts int) error {
		env := OpChunkEnvelope{
			ProtocolMajor: domain.SyncProtocolMajor,
			ProtocolMinor: domain.SyncProtocolMinor,
			Kind:          "snapshot",
			SpaceID:       meta.SpaceID,
			Epoch:         meta.GroupEpoch,
			HostID:        hostID,
			CreatedAt:     e.nowFn().UTC(),
			PartIndex:     partIdx,
			TotalParts:    totalParts,
			Ops:           partOps,
		}
		ct, err := e.encryptChunkWithAEAD(sub.OpsAEAD, sub.OpsKey, meta.SpaceID, meta.GroupEpoch, hostID, objKey, env)
		if err != nil {
			return err
		}
		if ext, ok := mb.(mailbox.ExtendedMailbox); ok {
			_, err = ext.PutWithOptions(pCtx, objKey, ct, "", false, mailbox.PutOptions{IsCompaction: isCompaction})
		} else {
			_, err = mb.Put(pCtx, objKey, ct)
		}
		return err
	}

	if len(ops) <= maxOpsPerSnapshotPart {
		return putPart(ctx, fmt.Sprintf("hosts/%s/snapshots/snap_%s.enc", hostID, hlc), ops, 0, 1)
	}
	type snapPart struct {
		objKey  string
		partIdx int
		ops     []domain.SyncOp
	}
	totalParts := (len(ops) + maxOpsPerSnapshotPart - 1) / maxOpsPerSnapshotPart
	parts := make([]snapPart, 0, totalParts)
	for start, partIdx := 0, 0; start < len(ops); start, partIdx = start+maxOpsPerSnapshotPart, partIdx+1 {
		end := start + maxOpsPerSnapshotPart
		if end > len(ops) {
			end = len(ops)
		}
		parts = append(parts, snapPart{
			objKey:  fmt.Sprintf("hosts/%s/snapshots/snap_%s_p%03dof%03d.enc", hostID, hlc, partIdx, totalParts),
			partIdx: partIdx,
			ops:     ops[start:end],
		})
	}
	wCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	workers := snapshotUploadWorkers
	if workers > len(parts) {
		workers = len(parts)
	}
	var nextIdx atomic.Int64
	var errOnce sync.Once
	var firstErr error
	var uploadedMu sync.Mutex
	var attemptedKeys []string
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for {
				idx := int(nextIdx.Add(1) - 1)
				if idx >= len(parts) || wCtx.Err() != nil {
					return
				}
				uploadedMu.Lock()
				attemptedKeys = append(attemptedKeys, parts[idx].objKey)
				uploadedMu.Unlock()
				if err := putPart(wCtx, parts[idx].objKey, parts[idx].ops, parts[idx].partIdx, totalParts); err != nil {
					errOnce.Do(func() {
						firstErr = err
						cancel()
					})
					return
				}
			}
		}()
	}
	wg.Wait()
	if firstErr != nil && len(attemptedKeys) > 0 {
		cleanCtx, cleanCancel := context.WithTimeout(context.Background(), 10*time.Second)
		deleteKeysParallel(cleanCtx, mb, attemptedKeys, mailboxDeleteWorkers)
		cleanCancel()
	}
	return firstErr
}

// CompactNow generates a fresh encrypted snapshot of local state and prunes covered self op chunks older than 7 days (§5.5).
func (e *Engine) CompactNow(ctx context.Context, pruneOld bool) error {
	return e.compactWithPolicy(ctx, pruneOld, false)
}

func (e *Engine) compactWithPolicy(ctx context.Context, pruneOld bool, emergency bool) error {
	e.mu.RLock()
	if !e.enabled || e.mb == nil || e.meta == nil {
		e.mu.RUnlock()
		return nil
	}
	mb := e.mb
	hostID := e.hostID
	attachDays := e.cfg.AttachmentMaxAgeDay
	e.mu.RUnlock()

	ops, err := e.store.ExportBaselineOps(ctx, hostID, attachDays)
	if err != nil {
		return err
	}
	if err := e.uploadSnapshot(ctx, ops, true); err != nil {
		return err
	}

	now := e.nowFn().UTC()
	opCutoff := now.Add(-opChunkRetentionAge)
	snapCutoff := now.Add(-chunkRetentionAge)
	retainGenerations := 2
	if emergency {
		// On 507 ErrQuotaExceeded, aggressively prune self op chunks covered by the newly uploaded
		// snapshot (older than 1h) and keep only the latest snapshot generation.
		opCutoff = now.Add(-1 * time.Hour)
		snapCutoff = now
		retainGenerations = 1
	}
	if pruneOld {
		selfPrefix := fmt.Sprintf("hosts/%s/", hostID)
		allHostObjs, hostsListErr := mb.List(ctx, "hosts/")
		var objs []mailbox.MailboxObject
		var selfListErr error
		if hostsListErr == nil {
			for _, o := range allHostObjs {
				if strings.HasPrefix(o.Key, selfPrefix) {
					objs = append(objs, o)
				}
			}
		} else {
			objs, selfListErr = mb.List(ctx, selfPrefix)
		}
		if hostsListErr == nil || selfListErr == nil {
			var snaps []mailbox.MailboxObject
			var keysToDelete []string
			for _, o := range objs {
				if strings.Contains(o.Key, "/ops/") {
					var isOld bool
					if !o.ModTime.IsZero() {
						isOld = o.ModTime.Before(opCutoff)
					} else if opMs, ok := extractOpChunkTimeMs(o.Key); ok {
						isOld = opMs < opCutoff.UnixMilli()
					}
					if !isOld && emergency {
						if opMs, ok := extractOpChunkTimeMs(o.Key); ok && opMs < opCutoff.UnixMilli() {
							isOld = true
						}
					}
					if isOld {
						keysToDelete = append(keysToDelete, o.Key)
					}
				} else if strings.Contains(o.Key, "/snapshots/") {
					snaps = append(snaps, o)
				}
			}
			// Group snapshots by generation so multi-part snapshots (_p000.._pNNN) are retained or pruned atomically.
			byGen := map[string][]mailbox.MailboxObject{}
			var genKeys []string
			for _, s := range snaps {
				gk := snapshotGenerationKey(s.Key)
				if _, ok := byGen[gk]; !ok {
					genKeys = append(genKeys, gk)
				}
				byGen[gk] = append(byGen[gk], s)
			}
			sort.Strings(genKeys)
			for i := 0; i < len(genKeys)-retainGenerations; i++ {
				parts := byGen[genKeys[i]]
				allOld := len(parts) > 0
				if !emergency {
					for _, p := range parts {
						var partOld bool
						if !p.ModTime.IsZero() {
							partOld = p.ModTime.Before(snapCutoff)
						} else if snapMs, ok := extractSnapshotTimeMs(p.Key); ok {
							partOld = snapMs < snapCutoff.UnixMilli()
						}
						if !partOld {
							allOld = false
							break
						}
					}
				}
				if allOld {
					for _, p := range parts {
						keysToDelete = append(keysToDelete, p.Key)
					}
				}
			}
			deleteKeysParallel(ctx, mb, keysToDelete, mailboxDeleteWorkers)
		}
		_, _ = e.store.PruneUploadedSyncOpsBefore(ctx, opCutoff)
		if hostsListErr == nil {
			safeAge := computeSafeTombstoneRetentionAge(now, hostID, allHostObjs)
			if pruner, ok := any(e.store).(interface {
				PruneStaleSyncMetadata(context.Context, time.Duration) error
			}); ok {
				_ = pruner.PruneStaleSyncMetadata(ctx, safeAge)
			}
		}
	}

	var metaToSave *domain.SyncSpaceMeta
	e.mu.Lock()
	e.opsSinceCompact = 0
	e.lastCompactionAt = now
	if e.state == "quota_exceeded" {
		e.state = "idle"
		e.lastError = ""
	}
	if e.meta != nil {
		ts := now
		e.meta.LastCompactionAt = &ts
		e.meta.UpdatedAt = now
		cp := *e.meta
		metaToSave = &cp
	}
	e.mu.Unlock()
	if metaToSave != nil {
		_ = e.store.SaveSyncSpaceMeta(ctx, *metaToSave)
	}
	return nil
}

// computeSafeTombstoneRetentionAge returns the minimum safe tombstone retention duration
// so tombstones newer than any offline peer's latest snapshot in hosts/ are never pruned
// (preventing zombie task resurrection when that peer comes back online).
func computeSafeTombstoneRetentionAge(now time.Time, selfHostID string, hostObjs []mailbox.MailboxObject) time.Duration {
	safeAge := tombstoneRetentionAge
	snapsByPeer := make(map[string][]string)
	modTimeByKey := make(map[string]time.Time)
	for _, o := range hostObjs {
		parts := strings.Split(o.Key, "/")
		if len(parts) < 4 || parts[0] != "hosts" || parts[2] != "snapshots" {
			continue
		}
		peerID := parts[1]
		if peerID == "" || peerID == selfHostID {
			continue
		}
		snapsByPeer[peerID] = append(snapsByPeer[peerID], o.Key)
		if !o.ModTime.IsZero() {
			modTimeByKey[o.Key] = o.ModTime.UTC()
		}
	}
	var oldestPeerSnapshot time.Time
	for _, sKeys := range snapsByPeer {
		var peerSnapTime time.Time
		if _, _, latestKey := selectLatestCompleteSnapshotGen(sKeys); latestKey != "" {
			if ms, ok := extractSnapshotTimeMs(latestKey); ok {
				peerSnapTime = time.UnixMilli(ms).UTC()
			} else if mt := modTimeByKey[latestKey]; !mt.IsZero() {
				peerSnapTime = mt
			}
		} else {
			// Conservative fallback if peer only has incomplete snapshot parts.
			for _, k := range sKeys {
				var cand time.Time
				if ms, ok := extractSnapshotTimeMs(k); ok {
					cand = time.UnixMilli(ms).UTC()
				} else if mt := modTimeByKey[k]; !mt.IsZero() {
					cand = mt
				}
				if !cand.IsZero() && (peerSnapTime.IsZero() || cand.Before(peerSnapTime)) {
					peerSnapTime = cand
				}
			}
		}
		if !peerSnapTime.IsZero() && (oldestPeerSnapshot.IsZero() || peerSnapTime.Before(oldestPeerSnapshot)) {
			oldestPeerSnapshot = peerSnapTime
		}
	}
	if !oldestPeerSnapshot.IsZero() && oldestPeerSnapshot.Before(now) {
		needed := now.Sub(oldestPeerSnapshot) + 24*time.Hour
		if needed > safeAge {
			safeAge = needed
		}
	}
	return safeAge
}

func collectBlobRefsFromOps(ops []domain.SyncOp, referenced map[string]bool) {
	for _, op := range ops {
		if op.ValueJSON == "" {
			continue
		}
		if op.EntityType == "task" {
			switch op.Field {
			case "screen_blob_sha256", "steps_blob_sha256", "diffs_blob_sha256":
				var h string
				if json.Unmarshal([]byte(op.ValueJSON), &h) == nil {
					if nh := strings.ToLower(strings.TrimSpace(h)); isValidHex64(nh) {
						referenced[nh] = true
					}
				}
				continue
			case "source_media":
				var media []struct {
					BlobSHA256 string `json:"blobSha256"`
				}
				if json.Unmarshal([]byte(op.ValueJSON), &media) == nil {
					for _, m := range media {
						if nh := strings.ToLower(strings.TrimSpace(m.BlobSHA256)); isValidHex64(nh) {
							referenced[nh] = true
						}
					}
				}
				continue
			}
		}
		if op.EntityType != "blob_ref" && op.EntityType != "run" && op.EntityType != "chat" &&
			!strings.Contains(op.ValueJSON, "Sha256") && !strings.Contains(op.ValueJSON, "blobHash") {
			continue
		}
		var ref struct {
			DeltaBlobSHA256  string `json:"deltaBlobSha256"`
			BlobSHA256       string `json:"blobSha256"`
			BlobHash         string `json:"blobHash"`
			ScreenBlobSHA256 string `json:"screenBlobSha256"`
			StepsBlobSHA256  string `json:"stepsBlobSha256"`
			DiffsBlobSHA256  string `json:"diffsBlobSha256"`
			Attachments      []struct {
				BlobSHA256 string `json:"blobSha256"`
			} `json:"attachments"`
		}
		if json.Unmarshal([]byte(op.ValueJSON), &ref) == nil {
			if h := strings.ToLower(strings.TrimSpace(ref.DeltaBlobSHA256)); h != "" {
				referenced[h] = true
			}
			if h := strings.ToLower(strings.TrimSpace(ref.BlobSHA256)); h != "" {
				referenced[h] = true
			}
			if h := strings.ToLower(strings.TrimSpace(ref.BlobHash)); h != "" {
				referenced[h] = true
			}
			if h := strings.ToLower(strings.TrimSpace(ref.ScreenBlobSHA256)); h != "" {
				referenced[h] = true
			}
			if h := strings.ToLower(strings.TrimSpace(ref.StepsBlobSHA256)); h != "" {
				referenced[h] = true
			}
			if h := strings.ToLower(strings.TrimSpace(ref.DiffsBlobSHA256)); h != "" {
				referenced[h] = true
			}
			for _, att := range ref.Attachments {
				if h := strings.ToLower(strings.TrimSpace(att.BlobSHA256)); h != "" {
					referenced[h] = true
				}
			}
		}
	}
}

// RunOrphanBlobGC runs fail-closed mark-and-sweep GC under a distributed lease, removing unreferenced blobs older than chunkRetentionAge (§5.5).
// Any failure listing/fetching/decrypting local refs, host objects, snapshots, or uncompacted ops aborts BEFORE deleting any blob.
// Chunk fetches run with bounded parallelism and the GC lease is automatically renewed if GC runs >60s.
func (e *Engine) RunOrphanBlobGC(ctx context.Context) error {
	_, err := e.runOrphanBlobGCWithCutoff(ctx, chunkRetentionAge, true)
	return err
}

func (e *Engine) runOrphanBlobGCWithCutoff(ctx context.Context, cutoffAge time.Duration, waitIfBusy bool) (bool, error) {
	return e.runOrphanBlobGCWithOptions(ctx, cutoffAge, waitIfBusy, false)
}

func (e *Engine) runOrphanBlobGCWithOptions(ctx context.Context, cutoffAge time.Duration, waitIfBusy, manualOverride bool) (bool, error) {
	if cutoffAge < 0 {
		cutoffAge = chunkRetentionAge
	}
	if waitIfBusy {
		e.blobGCMu.Lock()
		e.blobGCInFlight.Store(true)
		defer func() {
			e.blobGCInFlight.Store(false)
			e.blobGCMu.Unlock()
		}()
	} else {
		if !e.blobGCMu.TryLock() {
			return false, nil
		}
		e.blobGCInFlight.Store(true)
		defer func() {
			e.blobGCInFlight.Store(false)
			e.blobGCMu.Unlock()
		}()
	}

	tok, ok, err := e.acquireLeaseInternal(ctx, "worker:blob_gc", "", 2*time.Minute, manualOverride)
	if !ok {
		var held *LeaseHeldError
		var prefErr *LeasePreferredHostError
		if err == nil || errors.As(err, &held) || (!manualOverride && errors.As(err, &prefErr)) {
			return false, nil
		}
		return false, err
	}
	if err != nil {
		return false, err
	}
	gcCtx, gcCancel := context.WithCancel(ctx)
	renewStop := make(chan struct{})
	var renewWG sync.WaitGroup
	var leaseMu sync.Mutex
	var leaseLost atomic.Bool
	lastRenew := e.nowFn()
	maybeRenewLease := func() {
		leaseMu.Lock()
		if !leaseLost.Load() && e.nowFn().Sub(lastRenew) > 60*time.Second {
			if rErr := e.renewLeaseInternal(gcCtx, tok, 2*time.Minute, manualOverride); rErr == nil {
				lastRenew = e.nowFn()
			} else if isLeaseLostError(rErr) {
				leaseLost.Store(true)
				gcCancel()
			}
		}
		leaseMu.Unlock()
	}
	renewWG.Add(1)
	go func() {
		defer renewWG.Done()
		tk := time.NewTicker(60 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-renewStop:
				return
			case <-gcCtx.Done():
				return
			case <-tk.C:
				leaseMu.Lock()
				if !leaseLost.Load() {
					if rErr := e.RenewLease(gcCtx, tok, 2*time.Minute); rErr == nil {
						lastRenew = e.nowFn()
					} else if isLeaseLostError(rErr) {
						leaseLost.Store(true)
						gcCancel()
					}
				}
				leaseMu.Unlock()
			}
		}
	}()
	var releaseOnce sync.Once
	releaseLeaseNow := func() {
		releaseOnce.Do(func() {
			gcCancel()
			close(renewStop)
			renewWG.Wait()
			relCtx, relCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer relCancel()
			_ = e.ReleaseLease(relCtx, tok)
		})
	}
	defer releaseLeaseNow()

	e.mu.RLock()
	mb := e.mb
	metaCopy := e.meta
	subCopy := e.subkeys
	e.mu.RUnlock()
	if mb == nil {
		return false, nil
	}

	blobs, err := mb.List(gcCtx, "blobs/")
	if err != nil {
		return false, err
	}
	if len(blobs) == 0 {
		releaseLeaseNow()
		nowGC := e.nowFn().UTC()
		var metaToSave *domain.SyncSpaceMeta
		e.mu.Lock()
		e.lastGCAt = nowGC
		if e.meta != nil {
			ts := nowGC
			e.meta.LastGCAt = &ts
			e.meta.UpdatedAt = nowGC
			cp := *e.meta
			metaToSave = &cp
		}
		e.mu.Unlock()
		if metaToSave != nil {
			_ = e.store.SaveSyncSpaceMeta(ctx, *metaToSave)
		}
		return true, nil
	}
	// Collect referenced blob hashes from store (task_runs, attachments, blob_ref ops) — fail closed on error.
	referenced := map[string]bool{}
	storeRefs, sErr := e.store.ListReferencedBlobHashes(gcCtx)
	if sErr != nil {
		return false, fmt.Errorf("sync: orphan blob gc list store refs: %w", sErr)
	}
	for h := range storeRefs {
		if nh := strings.ToLower(strings.TrimSpace(h)); nh != "" {
			referenced[nh] = true
		}
	}
	runs, rErr := e.store.ListActiveTaskRuns(gcCtx, 30*24*time.Hour)
	if rErr != nil {
		return false, fmt.Errorf("sync: orphan blob gc list active runs: %w", rErr)
	}
	for _, r := range runs {
		if nh := strings.ToLower(strings.TrimSpace(r.DeltaBlobSHA256)); nh != "" {
			referenced[nh] = true
		}
	}
	// Fail-closed scan of all hosts' latest snapshots AND uncompacted ops newer than each host's latest snapshot.
	if metaCopy == nil || subCopy == nil {
		return false, errors.New("sync: orphan blob gc missing space metadata or subkeys")
	}
	hostObjs, hErr := mb.List(gcCtx, "hosts/")
	if hErr != nil {
		return false, fmt.Errorf("sync: orphan blob gc list hosts: %w", hErr)
	}
	snapsByHost := map[string][]string{}
	opsByHost := map[string][]string{}
	for _, o := range hostObjs {
		parts := strings.Split(o.Key, "/")
		if len(parts) < 4 || parts[0] != "hosts" {
			continue
		}
		switch parts[2] {
		case "snapshots":
			snapsByHost[parts[1]] = append(snapsByHost[parts[1]], o.Key)
		case "ops":
			opsByHost[parts[1]] = append(opsByHost[parts[1]], o.Key)
		}
	}
	allHosts := map[string]bool{}
	for hid := range snapsByHost {
		allHosts[hid] = true
	}
	for hid := range opsByHost {
		allHosts[hid] = true
	}

	type gcFetchItem struct {
		hostID string
		key    string
		isSnap bool
	}
	var fetchItems []gcFetchItem
	for hid := range allHosts {
		sKeys := snapsByHost[hid]
		sort.Strings(sKeys)
		var latestSnapMs int64
		if _, latestParts, latestSnap := selectLatestCompleteSnapshotGen(sKeys); len(latestParts) > 0 {
			if ms, ok := extractSnapshotTimeMs(latestSnap); ok {
				latestSnapMs = ms
			}
			for _, snapKey := range latestParts {
				fetchItems = append(fetchItems, gcFetchItem{hostID: hid, key: snapKey, isSnap: true})
			}
		}
		// Scan uncompacted ops chunks newer than (latestSnapMs - 5m skew) so freshly referenced blobs are preserved.
		opKeys := opsByHost[hid]
		sort.Strings(opKeys)
		skewCutoffMs := latestSnapMs - int64(5*time.Minute/time.Millisecond)
		for _, opKey := range opKeys {
			if latestSnapMs > 0 {
				if opMs, ok := extractOpChunkTimeMs(opKey); ok && opMs < skewCutoffMs {
					continue
				}
			}
			fetchItems = append(fetchItems, gcFetchItem{hostID: hid, key: opKey, isSnap: false})
		}
	}

	if len(fetchItems) > 0 {
		const orphanBlobGCWorkers = 6
		workers := len(fetchItems)
		if workers > orphanBlobGCWorkers {
			workers = orphanBlobGCWorkers
		}
		fetchCtx, fetchCancel := context.WithCancel(gcCtx)
		defer fetchCancel()

		jobs := make(chan gcFetchItem, len(fetchItems))
		for _, item := range fetchItems {
			jobs <- item
		}
		close(jobs)

		var refMu sync.Mutex
		var errMu sync.Mutex
		var firstErr error
		setErr := func(err error) {
			errMu.Lock()
			if firstErr == nil {
				firstErr = err
				fetchCancel()
			}
			errMu.Unlock()
		}

		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				localRefs := make(map[string]bool)
				for item := range jobs {
					if fetchCtx.Err() != nil {
						return
					}
					maybeRenewLease()
					raw, _, gErr := mb.Get(fetchCtx, item.key)
					if !item.isSnap && errors.Is(gErr, mailbox.ErrNotFound) {
						continue
					}
					if gErr != nil {
						if item.isSnap {
							setErr(fmt.Errorf("sync: orphan blob gc get snapshot %s: %w", item.key, gErr))
						} else {
							setErr(fmt.Errorf("sync: orphan blob gc get op chunk %s: %w", item.key, gErr))
						}
						return
					}
					env, dErr := e.decryptChunkAnySameKeyEpoch(subCopy.OpsKey, metaCopy.SpaceID, metaCopy.GroupEpoch, item.hostID, item.key, raw)
					if dErr != nil {
						if item.isSnap {
							setErr(fmt.Errorf("sync: orphan blob gc decrypt snapshot %s: %w", item.key, dErr))
						} else {
							setErr(fmt.Errorf("sync: orphan blob gc decrypt op chunk %s: %w", item.key, dErr))
						}
						return
					}
					collectBlobRefsFromOps(env.Ops, localRefs)
				}
				if len(localRefs) > 0 {
					refMu.Lock()
					for h := range localRefs {
						referenced[h] = true
					}
					refMu.Unlock()
				}
			}()
		}
		wg.Wait()
		if leaseLost.Load() {
			return false, nil
		}
		if firstErr != nil {
			return false, firstErr
		}
	}

	maybeRenewLease()
	if leaseLost.Load() || gcCtx.Err() != nil || (tok != nil && !e.IsLeaseHeldBySelf(tok.LogicalName)) {
		return false, nil
	}
	cutoff := e.nowFn().UTC().Add(-cutoffAge)
	var keysToDelete []string
	for _, b := range blobs {
		if b.ModTime.IsZero() || !b.ModTime.Before(cutoff) {
			continue
		}
		name := strings.ToLower(strings.TrimSuffix(filepath.Base(b.Key), ".enc"))
		if !referenced[name] {
			keysToDelete = append(keysToDelete, b.Key)
		}
	}
	if leaseLost.Load() || gcCtx.Err() != nil || (tok != nil && !e.IsLeaseHeldBySelf(tok.LogicalName)) {
		return false, nil
	}
	deleteKeysParallel(gcCtx, mb, keysToDelete, mailboxDeleteWorkers)
	if leaseLost.Load() || gcCtx.Err() != nil {
		return false, nil
	}
	releaseLeaseNow()
	nowGC := e.nowFn().UTC()
	var metaToSave *domain.SyncSpaceMeta
	e.mu.Lock()
	e.lastGCAt = nowGC
	if e.meta != nil {
		ts := nowGC
		e.meta.LastGCAt = &ts
		e.meta.UpdatedAt = nowGC
		cp := *e.meta
		metaToSave = &cp
	}
	e.mu.Unlock()
	if metaToSave != nil {
		_ = e.store.SaveSyncSpaceMeta(ctx, *metaToSave)
	}
	return true, nil
}

// GetSpaceUsageBreakdown lists mailbox objects under a bounded timeout and aggregates
// byte sizes and object counts across snapshots, ops, blobs, and other metadata objects.
func (e *Engine) GetSpaceUsageBreakdown(ctx context.Context) (map[string]any, error) {
	e.mu.RLock()
	enabled := e.enabled
	mb := e.mb
	e.mu.RUnlock()
	if !enabled || mb == nil {
		return nil, errors.New("sync: space is not enabled")
	}
	listCtx := ctx
	if listCtx == nil {
		listCtx = context.Background()
	}
	if _, hasDeadline := listCtx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		listCtx, cancel = context.WithTimeout(listCtx, 20*time.Second)
		defer cancel()
	}
	objs, err := mb.List(listCtx, "")
	if err != nil {
		return nil, err
	}
	var snapBytes, opsBytes, blobBytes, otherBytes int64
	var snapCount, opsCount, blobCount, otherCount int
	for _, o := range objs {
		sz := o.Size
		if sz < 0 {
			sz = 0
		}
		key := strings.TrimLeft(o.Key, "/")
		switch {
		case strings.HasPrefix(key, "blobs/"):
			blobBytes += sz
			blobCount++
		case strings.Contains(key, "/snapshots/"):
			snapBytes += sz
			snapCount++
		case strings.Contains(key, "/ops/"):
			opsBytes += sz
			opsCount++
		default:
			otherBytes += sz
			otherCount++
		}
	}
	totalBytes := snapBytes + opsBytes + blobBytes + otherBytes
	var usedBytes, quotaBytes int64
	if ext, ok := mb.(mailbox.ExtendedMailbox); ok {
		q := ext.LastQuota()
		usedBytes = q.UsedBytes
		quotaBytes = q.QuotaBytes
	}
	if usedBytes == 0 && totalBytes > 0 {
		usedBytes = totalBytes
	}
	return map[string]any{
		"snapshots":     map[string]any{"bytes": snapBytes, "count": snapCount},
		"ops":           map[string]any{"bytes": opsBytes, "count": opsCount},
		"blobs":         map[string]any{"bytes": blobBytes, "count": blobCount},
		"other":         map[string]any{"bytes": otherBytes, "count": otherCount},
		"snapshotBytes": snapBytes,
		"snapshotCount": snapCount,
		"opsBytes":      opsBytes,
		"opsCount":      opsCount,
		"blobBytes":     blobBytes,
		"blobCount":     blobCount,
		"otherBytes":    otherBytes,
		"otherCount":    otherCount,
		"objectCount":   snapCount + opsCount + blobCount + otherCount,
		"totalBytes":    totalBytes,
		"usedBytes":     usedBytes,
		"quotaBytes":    quotaBytes,
	}, nil
}

// refreshQuota refreshes cached quota counters from supporting mailbox backends.
func (e *Engine) refreshQuota(ctx context.Context) (mailbox.QuotaInfo, error) {
	e.mu.RLock()
	mb := e.mb
	e.mu.RUnlock()
	if mb == nil {
		return mailbox.QuotaInfo{}, errors.New("sync: space is not enabled")
	}
	qCtx := ctx
	if qCtx == nil {
		qCtx = context.Background()
	}
	if _, hasDeadline := qCtx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		qCtx, cancel = context.WithTimeout(qCtx, 15*time.Second)
		defer cancel()
	}
	_, err := mb.List(qCtx, "group.json")
	if ext, ok := mb.(mailbox.ExtendedMailbox); ok {
		return ext.LastQuota(), err
	}
	return mailbox.QuotaInfo{}, err
}

// CompactSnapshotOnly reclaims archived task blob references, flushes any queued local sync ops,
// and runs aggressive snapshot compaction without executing distributed OrphanBlobGC.
func (e *Engine) CompactSnapshotOnly(ctx context.Context) (map[string]any, error) {
	e.syncRunMu.Lock()
	defer e.syncRunMu.Unlock()

	e.mu.RLock()
	enabled := e.enabled
	mb := e.mb
	hasMeta := e.meta != nil
	e.mu.RUnlock()
	if !enabled || mb == nil || !hasMeta {
		return nil, errors.New("sync: space is not enabled")
	}

	reclaimedTasks := e.reclaimArchivedTaskBlobs(ctx)
	if reclaimedTasks > 0 {
		_ = e.FlushPendingOps(ctx)
	} else if pending, pErr := e.store.CountPendingSyncOps(ctx); pErr == nil && pending > 0 {
		_ = e.FlushPendingOps(ctx)
	}
	if err := e.compactWithPolicy(ctx, true, true); err != nil {
		e.handleMailboxError(ctx, err)
		return nil, err
	}
	return map[string]any{
		"ok":             true,
		"reclaimedTasks": reclaimedTasks,
	}, nil
}

// CompactAndGCNow performs on-demand aggressive compaction (keeping only the latest snapshot generation
// and pruning ops >1h old) followed by orphan blob GC with a 1-hour grace period, refreshes quota &
// usage breakdown, and returns before/after/reclaimed byte metrics along with live SyncStatus.
func (e *Engine) CompactAndGCNow(ctx context.Context) (map[string]any, error) {
	e.syncRunMu.Lock()
	defer e.syncRunMu.Unlock()

	e.mu.RLock()
	enabled := e.enabled
	mb := e.mb
	hasMeta := e.meta != nil
	e.mu.RUnlock()
	if !enabled || mb == nil || !hasMeta {
		return nil, errors.New("sync: space is not enabled")
	}

	var beforeBytes int64
	if beforeBreakdown, bErr := e.GetSpaceUsageBreakdown(ctx); bErr == nil {
		if v, ok := beforeBreakdown["usedBytes"].(int64); ok && v > 0 {
			beforeBytes = v
		} else if v, ok := beforeBreakdown["totalBytes"].(int64); ok {
			beforeBytes = v
		}
	} else if st := e.Status(ctx); st != nil {
		beforeBytes = st.UsedBytes
	}

	if e.reclaimArchivedTaskBlobs(ctx) > 0 {
		_ = e.FlushPendingOps(ctx)
	}
	if err := e.compactWithPolicy(ctx, true, true); err != nil {
		e.handleMailboxError(ctx, err)
		return nil, err
	}
	gcRan, err := e.runOrphanBlobGCWithOptions(ctx, 1*time.Hour, true, true)
	if err != nil {
		return nil, err
	}

	breakdown, bErr := e.GetSpaceUsageBreakdown(ctx)
	var afterBytes int64
	if bErr == nil && breakdown != nil {
		if v, ok := breakdown["usedBytes"].(int64); ok && v > 0 {
			afterBytes = v
		} else if v, ok := breakdown["totalBytes"].(int64); ok {
			afterBytes = v
		}
	} else {
		_, _ = e.refreshQuota(ctx)
		if st := e.Status(ctx); st != nil {
			afterBytes = st.UsedBytes
		}
	}

	reclaimedBytes := beforeBytes - afterBytes
	if reclaimedBytes < 0 {
		reclaimedBytes = 0
	}

	status := e.Status(ctx)
	e.emitStatus(ctx)
	res := map[string]any{
		"beforeBytes":    beforeBytes,
		"afterBytes":     afterBytes,
		"reclaimedBytes": reclaimedBytes,
		"breakdown":      breakdown,
		"status":         status,
	}
	if !gcRan {
		res["gcSkipped"] = true
		res["message"] = "其他设备正在执行孤立附件清理，已先完成快照压缩，请稍后再试"
	}
	return res, nil
}

// SetSelfUpdateProgress updates this host's self-update progress state in memory and
// asynchronously publishes an updated hosts/<hostId>/profile.enc snapshot (coalesced during downloads).
func (e *Engine) SetSelfUpdateProgress(state, targetVersion, errMsg string, progress int) {
	e.setSelfUpdateProgress(state, targetVersion, errMsg, progress, true)
}

// SetSelfUpdateProgressState records this host's self-update progress state in memory without
// spawning an async publish goroutine; callers should follow up synchronously with PublishProfileNow.
func (e *Engine) SetSelfUpdateProgressState(state, targetVersion, errMsg string, progress int) {
	e.setSelfUpdateProgress(state, targetVersion, errMsg, progress, false)
}

func (e *Engine) setSelfUpdateProgress(state, targetVersion, errMsg string, progress int, publishAsync bool) {
	if progress < 0 {
		progress = 0
	} else if progress > 100 {
		progress = 100
	}
	normState := strings.TrimSpace(state)
	now := e.nowFn().UTC()
	e.mu.Lock()
	e.selfUpdateState = normState
	e.selfUpdateTargetVer = strings.TrimSpace(targetVersion)
	e.selfUpdateError = strings.TrimSpace(errMsg)
	e.selfUpdateProgress = progress
	e.selfUpdateUpdatedAt = now
	enabled := e.enabled && e.mb != nil && e.meta != nil && e.subkeys != nil
	shouldPublish := false
	if enabled {
		stateChanged := normState != e.lastSelfUpdPubState
		progDelta := progress - e.lastSelfUpdPubProg
		if progDelta < 0 {
			progDelta = -progDelta
		}
		if !publishAsync || stateChanged || normState != "downloading" || e.lastSelfUpdPubAt.IsZero() || progDelta >= 10 || now.Sub(e.lastSelfUpdPubAt) >= 1500*time.Millisecond {
			shouldPublish = publishAsync
			e.lastSelfUpdPubAt = now
			e.lastSelfUpdPubState = normState
			e.lastSelfUpdPubProg = progress
		}
	}
	e.mu.Unlock()

	if !shouldPublish || e.closed.Load() {
		return
	}
	go func() {
		if e.closed.Load() {
			return
		}
		pubCtx, cancel := context.WithTimeout(e.lifecycleCtx(), 10*time.Second)
		defer cancel()
		_ = e.publishProfileThrottled(pubCtx, true)
	}()
}

// RefreshPeerProfiles performs a lightweight, rate-limited fetch of changed hosts/*/profile.enc
// objects from the mailbox so multi-host update progress and online status update promptly.
func (e *Engine) RefreshPeerProfiles(ctx context.Context) {
	if e == nil || e.closed.Load() {
		return
	}
	now := e.nowFn().UTC()
	e.mu.Lock()
	if !e.enabled || e.mb == nil || e.meta == nil || e.subkeys == nil {
		e.mu.Unlock()
		return
	}
	if !e.lastPeerProfileRefreshAt.IsZero() && now.Sub(e.lastPeerProfileRefreshAt) < 1500*time.Millisecond {
		e.mu.Unlock()
		return
	}
	e.lastPeerProfileRefreshAt = now
	mb := e.mb
	meta := *e.meta
	sub := e.subkeys
	selfHostID := e.hostID
	var peerHostIDs []string
	seenPeer := map[string]bool{}
	if e.group != nil {
		for _, m := range e.group.Members {
			hid := strings.TrimSpace(m.HostID)
			if hid == "" || hid == selfHostID || seenPeer[hid] {
				continue
			}
			if m.Role != "" && m.Role != domain.SyncRoleDesktopAdmin {
				continue
			}
			seenPeer[hid] = true
			peerHostIDs = append(peerHostIDs, hid)
		}
	}
	for hid := range e.peers {
		if hid != "" && hid != selfHostID && !seenPeer[hid] {
			seenPeer[hid] = true
			peerHostIDs = append(peerHostIDs, hid)
		}
	}
	e.mu.Unlock()

	// Prefer direct conditional GET per known peer (If-None-Match) to avoid List("hosts/") on every 1.5s poll.
	if cg, ok := mb.(mailbox.ConditionalGetter); ok && len(peerHostIDs) > 0 {
		for _, hid := range peerHostIDs {
			objKey := fmt.Sprintf("hosts/%s/profile.enc", hid)
			e.mu.RLock()
			prevETag := e.peerProfileHTTPETags[hid]
			e.mu.RUnlock()
			raw, newETag, notModified, gErr := cg.GetIfModified(ctx, objKey, prevETag)
			if gErr != nil {
				continue
			}
			if notModified {
				nowPeer := e.nowFn()
				e.mu.Lock()
				if curPeer, ok := e.peers[hid]; ok {
					curPeer.Online = nowPeer.Sub(curPeer.LastHeartbeat) <= peerOnlineWindow
					e.peers[hid] = curPeer
				}
				e.mu.Unlock()
				continue
			}
			pt, dErr := e.decryptObjectAnySameKeyEpoch("ops", sub.OpsKey, meta.SpaceID, meta.GroupEpoch, hid, objKey, raw)
			if dErr != nil {
				continue
			}
			var prof domain.SyncPeerProfile
			if json.Unmarshal(pt, &prof) != nil {
				continue
			}
			prof.Online = e.nowFn().Sub(prof.LastHeartbeat) <= peerOnlineWindow
			e.mu.Lock()
			e.peers[hid] = prof
			if newETag != "" {
				if e.peerProfileHTTPETags == nil {
					e.peerProfileHTTPETags = make(map[string]string)
				}
				e.peerProfileHTTPETags[hid] = newETag
			}
			e.mu.Unlock()
		}
		return
	}

	objs, err := mb.List(ctx, "hosts/")
	if err != nil {
		return
	}
	for _, o := range objs {
		parts := strings.Split(o.Key, "/")
		if len(parts) != 3 || parts[0] != "hosts" || parts[2] != "profile.enc" {
			continue
		}
		hid := parts[1]
		if hid == "" || hid == selfHostID {
			continue
		}
		stamp := o.ETag + "|" + strconv.FormatInt(o.ModTime.UnixNano(), 10) + "|" + strconv.FormatInt(o.Size, 10)
		e.mu.RLock()
		prevStamp := e.peerProfileETags[hid]
		_, hasPeer := e.peers[hid]
		e.mu.RUnlock()
		if prevStamp == stamp && hasPeer {
			continue
		}
		raw, _, gErr := mb.Get(ctx, o.Key)
		if gErr != nil {
			continue
		}
		pt, dErr := e.decryptObjectAnySameKeyEpoch("ops", sub.OpsKey, meta.SpaceID, meta.GroupEpoch, hid, o.Key, raw)
		if dErr != nil {
			continue
		}
		var prof domain.SyncPeerProfile
		if json.Unmarshal(pt, &prof) != nil {
			continue
		}
		prof.Online = e.nowFn().Sub(prof.LastHeartbeat) <= peerOnlineWindow
		e.mu.Lock()
		e.peers[hid] = prof
		e.peerProfileETags[hid] = stamp
		e.mu.Unlock()
	}
}

// SendRemoteUpdateCommand enqueues an encrypted remote update command for targetHostID via sync_ops
// (15-minute TTL) and triggers an immediate asynchronous push to the mailbox and LAN hot-sync peers.
func (e *Engine) SendRemoteUpdateCommand(ctx context.Context, targetHostID, targetVersion string, force bool) (domain.RemoteUpdateCommand, error) {
	targetHostID = strings.TrimSpace(targetHostID)
	if targetHostID == "" {
		return domain.RemoteUpdateCommand{}, errors.New("目标主机 ID 不能为空")
	}
	e.mu.RLock()
	enabled := e.enabled
	hostID := e.hostID
	hostName := e.hostName
	clk := e.clock
	e.mu.RUnlock()
	if !enabled || e.store == nil || hostID == "" || clk == nil {
		return domain.RemoteUpdateCommand{}, errors.New("多端同步未启用，无法发送远端更新指令")
	}

	now := e.nowFn().UTC()
	var randBuf [8]byte
	_, _ = rand.Read(randBuf[:])
	reqID := fmt.Sprintf("upd_%d_%s", now.UnixMilli(), hex.EncodeToString(randBuf[:]))

	cmd := domain.RemoteUpdateCommand{
		RequestID:           reqID,
		TargetHostID:        targetHostID,
		TargetVersion:       strings.TrimSpace(targetVersion),
		Force:               force,
		RequestedByHostID:   hostID,
		RequestedByHostName: hostName,
		RequestedAt:         now,
		ExpiresAt:           now.Add(15 * time.Minute),
	}
	rawCmd, err := json.Marshal(cmd)
	if err != nil {
		return domain.RemoteUpdateCommand{}, err
	}

	hlc := clk.Next()
	op := domain.SyncOp{
		OpID:       fmt.Sprintf("%s_%s_%s", hlc, hostID, reqID),
		HLC:        hlc,
		HostID:     hostID,
		EntityType: "host_cmd",
		EntityKey:  targetHostID,
		Field:      "remote_update",
		OpKind:     "set",
		ValueJSON:  string(rawCmd),
		CreatedAt:  now,
	}
	if err := e.store.AppendSyncOps(ctx, []domain.SyncOp{op}); err != nil {
		return domain.RemoteUpdateCommand{}, err
	}
	e.NotifyLocalWrite()
	if !e.closed.Load() {
		flushParent := ctx
		if flushParent == nil {
			flushParent = context.Background()
		}
		flushCtx, cancel := context.WithTimeout(flushParent, 8*time.Second)
		flushErr := e.FlushPendingOps(flushCtx)
		cancel()
		if flushErr != nil && !e.closed.Load() {
			go func() {
				if e.closed.Load() {
					return
				}
				retryCtx, retryCancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer retryCancel()
				_ = e.FlushPendingOps(retryCtx)
			}()
		}
	}
	return cmd, nil
}

func (e *Engine) acquireProfilePublishLock(ctx context.Context) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	e.mu.Lock()
	if e.profilePublishSem == nil {
		e.profilePublishSem = make(chan struct{}, 1)
	}
	sem := e.profilePublishSem
	e.mu.Unlock()

	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// PublishProfileNow synchronously writes the latest hosts/<hostId>/profile.enc snapshot
// to the mailbox, serializing with in-flight profile publishes and respecting ctx cancellation.
func (e *Engine) PublishProfileNow(ctx context.Context) error {
	if e == nil || e.closed.Load() {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return e.publishProfileThrottled(ctx, true)
}

func (e *Engine) publishProfile(ctx context.Context) error {
	return e.publishProfileThrottled(ctx, true)
}

func (e *Engine) publishProfileThrottled(ctx context.Context, force bool) error {
	unlock, lockErr := e.acquireProfilePublishLock(ctx)
	if lockErr != nil {
		return lockErr
	}
	defer unlock()

	e.mu.RLock()
	if !e.enabled || e.mb == nil || e.meta == nil || e.subkeys == nil {
		e.mu.RUnlock()
		return nil
	}
	mb := e.mb
	meta := *e.meta
	sub := e.subkeys
	hostID := e.hostID
	hostName := e.hostName
	routesFn := e.localRoutesProvider
	capsFn := e.hostCapabilitiesProvider
	lastProfAt := e.lastProfileAt
	lastProfSig := e.lastProfileSig
	updateState := e.selfUpdateState
	updateProgress := e.selfUpdateProgress
	updateTargetVer := e.selfUpdateTargetVer
	updateErr := e.selfUpdateError
	updateUpdatedAt := e.selfUpdateUpdatedAt
	e.mu.RUnlock()

	// Always publish the real OS hostname in profile.enc so clearing aliases never leaves stale aliased names behind.

	activeRuns := e.selfActiveRuns(ctx)
	var mappedRepos []string
	var repoEntries []domain.SyncPeerRepo
	var repoSigs []string
	if mps, err := e.store.ListLocalRepoMappings(ctx); err == nil {
		for _, mp := range mps {
			mappedRepos = append(mappedRepos, mp.RepoName)
			cid := strings.TrimSpace(mp.RepoCanonicalID)
			name := strings.TrimSpace(mp.RepoName)
			if cid != "" || name != "" {
				repoEntries = append(repoEntries, domain.SyncPeerRepo{
					CanonicalID: cid,
					Name:        name,
				})
				repoSigs = append(repoSigs, cid+"="+name)
			}
		}
	}
	var maxConcurrency int
	var readyStations []domain.SyncPeerStation
	var stationSigs []string
	if capsFn != nil {
		maxConcurrency, readyStations = capsFn()
		for _, st := range readyStations {
			rFlag := "0"
			if st.Ready {
				rFlag = "1"
			}
			stationSigs = append(stationSigs, fmt.Sprintf("%s:%s:%s:%s:%s",
				string(st.ID), rFlag, st.Name, st.DefaultModel, strings.Join(st.SubAgents, "/")))
		}
	}
	var connectRoutes []string
	if routesFn != nil {
		connectRoutes = routesFn()
	}
	var connectEnabledPtr *bool
	connSig := "nil"
	var mobileConnectEnabledPtr *bool
	mobileConnSig := "nil"
	e.mu.RLock()
	connEnabledFn := e.connectEnabledProvider
	mobileConnEnabledFn := e.mobileConnectEnabledProvider
	e.mu.RUnlock()
	if connEnabledFn != nil {
		v := connEnabledFn()
		connectEnabledPtr = &v
		if v {
			connSig = "1"
		} else {
			connSig = "0"
		}
	}
	if mobileConnEnabledFn != nil {
		v := mobileConnEnabledFn()
		mobileConnectEnabledPtr = &v
		if v {
			mobileConnSig = "1"
		} else {
			mobileConnSig = "0"
		}
	}
	sig := fmt.Sprintf("%s|%d|%d|%s|%s|%s|%s|%s|%s|%s|%d|%s|%s",
		hostName, activeRuns, maxConcurrency, connSig, mobileConnSig,
		strings.Join(mappedRepos, ","), strings.Join(repoSigs, ","),
		strings.Join(stationSigs, ","), strings.Join(connectRoutes, ","),
		updateState, updateProgress, updateTargetVer, updateErr)
	now := e.nowFn().UTC()
	if !force && sig == lastProfSig && !lastProfAt.IsZero() && now.Sub(lastProfAt) < profilePublishMinGap {
		return nil
	}
	prof := domain.SyncPeerProfile{
		HostID:               hostID,
		HostName:             hostName,
		Role:                 domain.SyncRoleDesktopAdmin,
		Online:               true,
		ConnectEnabled:       connectEnabledPtr,
		MobileConnectEnabled: mobileConnectEnabledPtr,
		ActiveRuns:          activeRuns,
		MaxConcurrency:      maxConcurrency,
		LastHeartbeat:       now,
		MappedRepos:         mappedRepos,
		ReadyStations:       readyStations,
		RepoEntries:         repoEntries,
		ConnectRoutes:       connectRoutes,
		AppVersion:          buildinfo.Version,
		UpdateState:         updateState,
		UpdateProgress:      updateProgress,
		UpdateTargetVersion: updateTargetVer,
		UpdateError:         updateErr,
		UpdateUpdatedAt:     updateUpdatedAt,
	}
	raw, _ := json.Marshal(prof)
	objKey := fmt.Sprintf("hosts/%s/profile.enc", hostID)
	var (
		ct  []byte
		err error
	)
	if sub.OpsAEAD != nil {
		ct, err = EncryptObjectWithAEAD(sub.OpsAEAD, meta.SpaceID, meta.GroupEpoch, hostID, objKey, raw)
	} else {
		ct, err = EncryptObject(sub.OpsKey, meta.SpaceID, meta.GroupEpoch, hostID, objKey, raw)
	}
	if err != nil {
		return err
	}
	if _, err = mb.Put(ctx, objKey, ct); err != nil {
		return err
	}
	e.mu.Lock()
	e.lastProfileAt = now
	e.lastProfileSig = sig
	e.lastSelfActiveRuns = activeRuns
	e.mu.Unlock()
	return nil
}

func (e *Engine) checkDualRunConflicts(ctx context.Context) {
	runs, err := e.store.ListActiveTaskRuns(ctx, 90*time.Second)
	if err != nil || len(runs) <= 1 {
		return
	}
	byTask := map[string][]domain.TaskRunProjection{}
	for _, r := range runs {
		byTask[r.SyncKey] = append(byTask[r.SyncKey], r)
	}
	now := e.nowFn().UTC()
	selfID := e.SelfHostID()
	for _, list := range byTask {
		if len(list) <= 1 {
			continue
		}
		// Retire superseded zombie runs from our own host (e.g., left behind by an abrupt restart <90s ago)
		// so they cannot pollute TaskRun projections or masquerade as concurrent executions.
		var newestSelf *domain.TaskRunProjection
		selfCount := 0
		for i := range list {
			r := &list[i]
			if r.OwnerHostID != selfID || (r.Status != domain.StatusRunning && r.Status != domain.StatusNeedsMe) || r.ConflictPaused {
				continue
			}
			selfCount++
			if newestSelf == nil || r.HLC > newestSelf.HLC || (r.HLC == newestSelf.HLC && r.UpdatedAt.After(newestSelf.UpdatedAt)) {
				newestSelf = r
			}
		}
		if selfCount > 1 && newestSelf != nil {
			for _, r := range list {
				if r.OwnerHostID == selfID && r.RunID != newestSelf.RunID &&
					(r.Status == domain.StatusRunning || r.Status == domain.StatusNeedsMe) && !r.ConflictPaused {
					stale := r
					stale.Status = domain.StatusPaused
					stale.Phase = "已被新会话接替"
					stale.UpdatedAt = now
					_ = e.store.UpsertTaskRun(ctx, stale)
				}
			}
		}

		res := ResolveDualRunConflict(list, now, 90*time.Second)
		if !res.HasConflict || res.Winner.OwnerHostID == selfID {
			continue
		}
		hadSelfLoser := false
		for _, loser := range res.Losers {
			if loser.OwnerHostID == selfID {
				loser.ConflictPaused = true
				loser.Status = domain.StatusPaused
				loser.Phase = "离线双开冲突已暂停（禁止推送/回写）"
				_ = e.store.UpsertTaskRun(ctx, loser)
				hadSelfLoser = true
			}
		}
		if hadSelfLoser && e.onDualRunConflict != nil {
			e.onDualRunConflict(ctx, res)
		}
	}
}

func (e *Engine) handleMailboxError(ctx context.Context, err error) {
	if err == nil {
		return
	}
	e.mu.Lock()
	switch {
	case errors.Is(err, mailbox.ErrSpaceFrozen):
		e.state = "frozen"
		e.lastError = "同步空间已被管理员冻结，已暂停后台自动重试"
		e.groupCheckNeeded = false
	case errors.Is(err, mailbox.ErrQuotaExceeded):
		e.state = "quota_exceeded"
		e.lastError = "同步空间配额已满，清理旧数据或扩容后可继续同步"
		e.groupCheckNeeded = false
	case errors.Is(err, mailbox.ErrForbidden):
		e.state = "error"
		e.lastError = "设备同步权限已失效或已被移出空间，请重新配对或使用 24 词恢复口令"
		e.groupCheckNeeded = false
	default:
		e.state = "offline"
		e.lastError = err.Error()
	}
	e.mu.Unlock()
	e.emitStatus(ctx)
}

// --- SyncCoordinator interface methods ---

// LeasePreferredHostError indicates a non-preferred host deferred background/automatic
// execution because the space's preferred execution host is currently online.
type LeasePreferredHostError struct {
	LogicalName     string
	PreferredHostID string
}

func (e *LeasePreferredHostError) Error() string {
	if e == nil {
		return "已让位给优先执行主机"
	}
	return fmt.Sprintf("租约 %s 已让位给在线的优先执行主机 %s", e.LogicalName, e.PreferredHostID)
}

type cachedRemoteLease struct {
	holder     LeasePayload
	recheckAt  time.Time
}

func (e *Engine) AcquireLease(ctx context.Context, logicalName, runID string, ttl time.Duration) (*domain.SyncLeaseToken, bool, error) {
	return e.acquireLeaseInternal(ctx, logicalName, runID, ttl, false)
}

func (e *Engine) acquireLeaseInternal(ctx context.Context, logicalName, runID string, ttl time.Duration, bypassPreferredDefer bool) (*domain.SyncLeaseToken, bool, error) {
	isWorkerLease := strings.HasPrefix(logicalName, "worker:")
	isAutoLease := strings.HasPrefix(logicalName, "auto:")
	e.mu.RLock()
	if !e.enabled || e.leases == nil {
		e.mu.RUnlock()
		return nil, true, nil
	}
	lm := e.leases
	selfHostID := e.hostID
	cached, hasCached := e.remoteLeaseHolders[logicalName]
	var heldCopy LeaseHandle
	hasHeld := false
	if isWorkerLease {
		if h := e.heldLeases[logicalName]; h != nil {
			heldCopy = *h
			hasHeld = true
		}
	}
	e.mu.RUnlock()

	if !bypassPreferredDefer && (isWorkerLease || isAutoLease) {
		if prefID, deferExec := e.ShouldDeferAutoExecution(ctx, logicalName); deferExec {
			if isWorkerLease && hasHeld {
				e.mu.Lock()
				var toRelease *LeaseHandle
				if cur, ok := e.heldLeases[logicalName]; ok && cur != nil && cur.Payload.ClaimID == heldCopy.Payload.ClaimID {
					toRelease = cur
					delete(e.heldLeases, logicalName)
				}
				e.mu.Unlock()
				if toRelease != nil && lm != nil {
					baseCtx := ctx
					if baseCtx == nil {
						baseCtx = context.Background()
					}
					relCtx, cancel := context.WithTimeout(context.WithoutCancel(baseCtx), 5*time.Second)
					_ = lm.Release(relCtx, toRelease)
					cancel()
				}
			}
			return nil, false, &LeasePreferredHostError{
				LogicalName:     logicalName,
				PreferredHostID: prefID,
			}
		}
	}

	now := e.nowFn()
	nowMs := now.UTC().UnixMilli()
	if hasCached && now.Before(cached.recheckAt) && cached.holder.ExpiresAtMs > nowMs {
		return nil, false, &LeaseHeldError{LogicalName: logicalName, Holder: cached.holder}
	}

	// Wave-42: Worker lease local short-circuit (0 HTTP) & direct If-Match renew fast path (1 PUT).
	if isWorkerLease && hasHeld && heldCopy.Payload.OwnerHostID == selfHostID && heldCopy.Payload.ExpiresAtMs > nowMs {
		effectiveTTL := ttl
		if effectiveTTL <= 0 {
			effectiveTTL = 90 * time.Second
		}
		renewMargin := 30 * time.Second
		if effectiveTTL/4 < renewMargin {
			renewMargin = effectiveTTL / 4
		}
		if heldCopy.Payload.ExpiresAtMs > nowMs+renewMargin.Milliseconds() {
			return &domain.SyncLeaseToken{
				LogicalName: heldCopy.LogicalName,
				ObjectKey:   heldCopy.ObjectKey,
				ETag:        heldCopy.ETag,
				ClaimID:     heldCopy.Payload.ClaimID,
				OwnerHostID: heldCopy.Payload.OwnerHostID,
				ExpiresAtMs: heldCopy.Payload.ExpiresAtMs,
			}, true, nil
		}
		if rErr := lm.Renew(ctx, &heldCopy, ttl); rErr == nil {
			updated := heldCopy
			e.mu.Lock()
			if e.heldLeases == nil {
				e.heldLeases = make(map[string]*LeaseHandle)
			}
			e.heldLeases[logicalName] = &updated
			delete(e.remoteLeaseHolders, logicalName)
			e.mu.Unlock()
			return &domain.SyncLeaseToken{
				LogicalName: updated.LogicalName,
				ObjectKey:   updated.ObjectKey,
				ETag:        updated.ETag,
				ClaimID:     updated.Payload.ClaimID,
				OwnerHostID: updated.Payload.OwnerHostID,
				ExpiresAtMs: updated.Payload.ExpiresAtMs,
			}, true, nil
		} else if isLeaseLostError(rErr) {
			e.mu.Lock()
			if cur, ok := e.heldLeases[logicalName]; ok && cur != nil && cur.Payload.ClaimID == heldCopy.Payload.ClaimID {
				delete(e.heldLeases, logicalName)
			}
			e.mu.Unlock()
		}
		// Renew failed (e.g., 412 conflict or expired): fall through cleanly to full lm.Acquire.
	}

	h, err := lm.Acquire(ctx, logicalName, runID, ttl)
	if err != nil {
		var held *LeaseHeldError
		if errors.As(err, &held) {
			e.mu.Lock()
			delete(e.heldLeases, logicalName)
			if isWorkerLease && logicalName != "worker:blob_gc" && held.Holder.ExpiresAtMs > nowMs {
				recheck := remoteLeaseRecheckAt(logicalName, now, held.Holder.ExpiresAtMs, ttl)
				if e.remoteLeaseHolders == nil {
					e.remoteLeaseHolders = make(map[string]cachedRemoteLease)
				}
				e.remoteLeaseHolders[logicalName] = cachedRemoteLease{holder: held.Holder, recheckAt: recheck}
			}
			e.mu.Unlock()
			return nil, false, held
		}
		// When offline / unreachable, allow local execution (protected by offline dual-run circuit breaker on reconnect).
		return nil, true, nil
	}
	e.mu.Lock()
	if e.heldLeases == nil {
		e.heldLeases = make(map[string]*LeaseHandle)
	}
	e.heldLeases[logicalName] = h
	delete(e.remoteLeaseHolders, logicalName)
	e.mu.Unlock()
	return &domain.SyncLeaseToken{
		LogicalName: h.LogicalName,
		ObjectKey:   h.ObjectKey,
		ETag:        h.ETag,
		ClaimID:     h.Payload.ClaimID,
		OwnerHostID: h.Payload.OwnerHostID,
		ExpiresAtMs: h.Payload.ExpiresAtMs,
	}, true, nil
}

func (e *Engine) evictExpiredLeasesLocked() {
	nowMs := e.nowFn().UTC().UnixMilli()
	for k, h := range e.heldLeases {
		if h == nil || h.Payload.ExpiresAtMs <= nowMs {
			delete(e.heldLeases, k)
		}
	}
}

func isLeaseLostError(err error) bool {
	if err == nil {
		return false
	}
	var held *LeaseHeldError
	return errors.Is(err, mailbox.ErrPreconditionFailed) ||
		errors.Is(err, mailbox.ErrNotFound) ||
		errors.As(err, &held)
}

func remoteLeaseRecheckAt(logicalName string, now time.Time, expiresAtMs int64, ttl time.Duration) time.Time {
	recheck := time.UnixMilli(expiresAtMs)
	var capAt time.Time
	if logicalName == "worker:dingtalk_intake" {
		// Preserve fast standby takeover for early-releasable intake lease.
		capAt = now.Add(45 * time.Second)
	} else {
		maxCap := 5 * time.Minute
		if ttl > 0 && ttl < maxCap {
			maxCap = ttl
		}
		capAt = now.Add(maxCap)
	}
	if recheck.After(capAt) {
		recheck = capAt
	}
	return recheck
}

func (e *Engine) RenewLease(ctx context.Context, tok *domain.SyncLeaseToken, ttl time.Duration) error {
	return e.renewLeaseInternal(ctx, tok, ttl, false)
}

func (e *Engine) renewLeaseInternal(ctx context.Context, tok *domain.SyncLeaseToken, ttl time.Duration, bypassPreferredDefer bool) error {
	if tok == nil {
		return nil
	}
	if !bypassPreferredDefer && strings.HasPrefix(tok.LogicalName, "worker:") {
		if prefID, deferExec := e.ShouldDeferAutoExecution(ctx, tok.LogicalName); deferExec {
			baseCtx := ctx
			if baseCtx == nil {
				baseCtx = context.Background()
			}
			relCtx, cancel := context.WithTimeout(context.WithoutCancel(baseCtx), 5*time.Second)
			_ = e.ReleaseLease(relCtx, tok)
			cancel()
			return &LeasePreferredHostError{
				LogicalName:     tok.LogicalName,
				PreferredHostID: prefID,
			}
		}
	}
	e.mu.RLock()
	lm := e.leases
	h := e.heldLeases[tok.LogicalName]
	var hCopy LeaseHandle
	hasH := h != nil
	if hasH {
		hCopy = *h
	}
	e.mu.RUnlock()
	if lm == nil || !hasH {
		return nil
	}
	if err := lm.Renew(ctx, &hCopy, ttl); err != nil {
		if isLeaseLostError(err) {
			var held *LeaseHeldError
			hasHeldErr := errors.As(err, &held)
			now := e.nowFn()
			nowMs := now.UTC().UnixMilli()
			e.mu.Lock()
			if cur, ok := e.heldLeases[tok.LogicalName]; ok && cur != nil && cur.Payload.ClaimID == hCopy.Payload.ClaimID {
				delete(e.heldLeases, tok.LogicalName)
			}
			if hasHeldErr && strings.HasPrefix(tok.LogicalName, "worker:") && held.Holder.ExpiresAtMs > nowMs {
				recheck := remoteLeaseRecheckAt(tok.LogicalName, now, held.Holder.ExpiresAtMs, ttl)
				if e.remoteLeaseHolders == nil {
					e.remoteLeaseHolders = make(map[string]cachedRemoteLease)
				}
				e.remoteLeaseHolders[tok.LogicalName] = cachedRemoteLease{holder: held.Holder, recheckAt: recheck}
			}
			e.mu.Unlock()
		}
		return err
	}
	e.mu.Lock()
	if cur, ok := e.heldLeases[tok.LogicalName]; ok && cur != nil && cur.Payload.ClaimID == hCopy.Payload.ClaimID {
		updated := hCopy
		e.heldLeases[tok.LogicalName] = &updated
	}
	e.mu.Unlock()
	tok.ETag = hCopy.ETag
	tok.ExpiresAtMs = hCopy.Payload.ExpiresAtMs
	return nil
}

func (e *Engine) ReleaseLease(ctx context.Context, tok *domain.SyncLeaseToken) error {
	if tok == nil {
		return nil
	}
	e.mu.Lock()
	lm := e.leases
	h := e.heldLeases[tok.LogicalName]
	if h == nil {
		delete(e.heldLeases, tok.LogicalName)
		e.mu.Unlock()
		return nil
	}
	if tok.ClaimID != "" {
		if h.Payload.ClaimID != tok.ClaimID {
			e.mu.Unlock()
			return nil
		}
	} else if tok.ETag != "" && h.ETag != tok.ETag {
		e.mu.Unlock()
		return nil
	}
	delete(e.heldLeases, tok.LogicalName)
	e.mu.Unlock()
	if lm == nil {
		return nil
	}
	return lm.Release(ctx, h)
}

func (e *Engine) IsLeaseHeldBySelf(logicalName string) bool {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if !e.enabled {
		return true
	}
	h, ok := e.heldLeases[logicalName]
	if !ok || h == nil {
		return false
	}
	return h.Payload.ExpiresAtMs > e.nowFn().UTC().UnixMilli()
}

func (e *Engine) PublishTaskRun(ctx context.Context, run domain.TaskRunProjection) error {
	e.mu.RLock()
	if !e.enabled {
		e.mu.RUnlock()
		return nil
	}
	run.OwnerHostID = e.hostID
	run.OwnerHostName = e.hostName
	if run.HLC == "" && e.clock != nil {
		run.HLC = e.clock.Next()
	}
	e.mu.RUnlock()
	if run.HeartbeatAt.IsZero() {
		run.HeartbeatAt = e.nowFn().UTC()
	}
	if err := e.store.UpsertTaskRun(ctx, run); err != nil {
		return err
	}
	e.NotifyLocalWrite()
	return nil
}

func (e *Engine) UploadWorkspaceDelta(ctx context.Context, repoDir string) (blobSHA256, baseCommitSHA, canonicalRepoID string, err error) {
	e.mu.RLock()
	if !e.enabled || e.mb == nil || e.meta == nil || e.subkeys == nil {
		e.mu.RUnlock()
		return "", "", "", errors.New("同步未启用")
	}
	mb := e.mb
	meta := *e.meta
	sub := e.subkeys
	e.mu.RUnlock()

	bundle, err := BuildWorkspaceDelta(ctx, repoDir)
	if err != nil {
		return "", "", "", err
	}
	encoded, err := EncodeWorkspaceDelta(bundle)
	if err != nil {
		return "", "", "", err
	}
	sum := sha256.Sum256(encoded)
	blobHash := hex.EncodeToString(sum[:])
	objKey := "blobs/" + blobHash + ".enc"
	var ct []byte
	if sub.BlobAEAD != nil {
		ct, err = EncryptObjectWithAEAD(sub.BlobAEAD, meta.SpaceID, meta.GroupEpoch, "blob", objKey, encoded)
	} else {
		ct, err = EncryptObject(sub.BlobKey, meta.SpaceID, meta.GroupEpoch, "blob", objKey, encoded)
	}
	if err != nil {
		return "", "", "", err
	}
	if _, err := mb.Put(ctx, objKey, ct); err != nil {
		return "", "", "", err
	}
	// Honor optional per-repo auto_on_pause WIP branch push if user explicitly enabled it.
	if bundle.RepoCanonicalID != "" {
		if mappings, mErr := e.store.ListLocalRepoMappings(ctx); mErr == nil {
			for _, mp := range mappings {
				if mp.RepoCanonicalID == bundle.RepoCanonicalID && mp.WIPBranchMode == domain.WIPModeAutoOnPause {
					_, _ = PushWIPBranch(ctx, repoDir, bundle.RepoCanonicalID, e.SelfHostID())
					break
				}
			}
		}
	}
	return blobHash, bundle.BaseCommitSHA, bundle.RepoCanonicalID, nil
}

// DownloadWorkspaceDelta fetches and decrypts a workspace delta blob by SHA-256 hash.
func (e *Engine) DownloadWorkspaceDelta(ctx context.Context, blobSHA256 string) (*domain.WorkspaceDeltaBundle, error) {
	sha := strings.ToLower(strings.TrimSpace(blobSHA256))
	if !isValidHex64(sha) {
		return nil, fmt.Errorf("sync: invalid workspace delta blob sha256 %q", sha)
	}
	e.mu.RLock()
	if !e.enabled || e.mb == nil || e.meta == nil || e.subkeys == nil {
		e.mu.RUnlock()
		return nil, errors.New("同步未启用")
	}
	mb := e.mb
	meta := *e.meta
	sub := e.subkeys
	e.mu.RUnlock()

	objKey := "blobs/" + sha + ".enc"
	ct, _, err := mb.Get(ctx, objKey)
	if err != nil {
		return nil, err
	}
	gzBytes, err := e.decryptObjectAnySameKeyEpoch("blob", sub.BlobKey, meta.SpaceID, meta.GroupEpoch, "blob", objKey, ct)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(gzBytes)
	if got := hex.EncodeToString(sum[:]); got != sha {
		return nil, fmt.Errorf("sync: decrypted workspace delta sha256 mismatch: want %s got %s", sha, got)
	}
	return DecodeWorkspaceDelta(gzBytes)
}

func isValidHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func encryptRawAESGCMWithAEAD(gcm cipher.AEAD, key, aad, plaintext []byte) ([]byte, error) {
	if gcm == nil {
		var err error
		gcm, err = connectproto.NewAESGCMAEAD(key)
		if err != nil {
			return nil, err
		}
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	out := make([]byte, len(nonce), len(nonce)+len(plaintext)+gcm.Overhead())
	copy(out, nonce)
	return gcm.Seal(out, nonce, plaintext, aad), nil
}

func encryptRawAESGCM(key, aad, plaintext []byte) ([]byte, error) {
	return encryptRawAESGCMWithAEAD(nil, key, aad, plaintext)
}

func decryptRawAESGCMWithAEAD(gcm cipher.AEAD, key, aad, ct []byte) ([]byte, error) {
	if gcm == nil {
		var err error
		gcm, err = connectproto.NewAESGCMAEAD(key)
		if err != nil {
			return nil, err
		}
	}
	if len(ct) < gcm.NonceSize()+gcm.Overhead() {
		return nil, errors.New("sync: ciphertext too short")
	}
	nonce := ct[:gcm.NonceSize()]
	body := ct[gcm.NonceSize():]
	return gcm.Open(nil, nonce, body, aad)
}

func decryptRawAESGCM(key, aad, ct []byte) ([]byte, error) {
	return decryptRawAESGCMWithAEAD(nil, key, aad, ct)
}

func (e *Engine) markBlobUploadedLocked(sha256Hex string) {
	if e.uploadedBlobs == nil {
		e.uploadedBlobs = make(map[string]bool)
	}
	if len(e.uploadedBlobs) >= maxUploadedBlobsCache {
		e.uploadedBlobs = make(map[string]bool, 256)
	}
	e.uploadedBlobs[sha256Hex] = true
	delete(e.uploadedBlobRetryAfter, sha256Hex)
}

func (e *Engine) markBlobRetryAfterLocked(sha256Hex string, until time.Time) {
	if e.uploadedBlobRetryAfter == nil {
		e.uploadedBlobRetryAfter = make(map[string]time.Time)
	}
	if len(e.uploadedBlobRetryAfter) >= maxUploadedBlobsCache {
		now := e.nowFn()
		for k, exp := range e.uploadedBlobRetryAfter {
			if !now.Before(exp) {
				delete(e.uploadedBlobRetryAfter, k)
			}
		}
		if len(e.uploadedBlobRetryAfter) >= maxUploadedBlobsCache {
			e.uploadedBlobRetryAfter = make(map[string]time.Time, 64)
		}
	}
	e.uploadedBlobRetryAfter[sha256Hex] = until
}

// UploadBlobBytes computes the SHA-256 digest of plain, encrypts & uploads it to blobs/<sha256>.enc,
// and returns the lowercase hex digest.
func (e *Engine) UploadBlobBytes(ctx context.Context, plain []byte) (string, error) {
	sum := sha256.Sum256(plain)
	shaHex := hex.EncodeToString(sum[:])
	if err := e.UploadBlob(ctx, shaHex, plain); err != nil {
		return "", err
	}
	return shaHex, nil
}

// DownloadBlobBytes downloads, decrypts, and verifies blobs/<sha256Hex>.enc.
func (e *Engine) DownloadBlobBytes(ctx context.Context, sha256Hex string) ([]byte, error) {
	return e.DownloadBlob(ctx, sha256Hex)
}

func gzipCompressBytes(plain []byte) ([]byte, error) {
	var buf bytes.Buffer
	gz := chunkGzipWriterPool.Get().(*gzip.Writer)
	gz.Reset(&buf)
	_, wErr := gz.Write(plain)
	cErr := gz.Close()
	gz.Reset(io.Discard)
	chunkGzipWriterPool.Put(gz)
	if wErr != nil {
		return nil, wErr
	}
	if cErr != nil {
		return nil, cErr
	}
	return buf.Bytes(), nil
}

// UploadBlob encrypts plaintext bytes with subkeys.BlobKey (AES-256-GCM, AAD = spaceID|blob|sha256Hex)
// and stores the ciphertext at blobs/<sha256Hex>.enc.
func (e *Engine) UploadBlob(ctx context.Context, sha256Hex string, plain []byte) error {
	sha256Hex = strings.ToLower(strings.TrimSpace(sha256Hex))
	if !isValidHex64(sha256Hex) {
		return fmt.Errorf("sync: invalid blob sha256 %q", sha256Hex)
	}
	sum := sha256.Sum256(plain)
	if got := hex.EncodeToString(sum[:]); got != sha256Hex {
		return fmt.Errorf("sync: blob sha256 mismatch: want %s got %s", sha256Hex, got)
	}
	e.mu.RLock()
	if !e.enabled || e.mb == nil || e.meta == nil || e.subkeys == nil || len(e.subkeys.BlobKey) != 32 {
		e.mu.RUnlock()
		return errors.New("同步未启用")
	}
	mb := e.mb
	meta := *e.meta
	blobKey := append([]byte(nil), e.subkeys.BlobKey...)
	blobAEAD := e.subkeys.BlobAEAD
	e.mu.RUnlock()

	aad := []byte(meta.SpaceID + "|blob|" + sha256Hex)
	ct, err := encryptRawAESGCMWithAEAD(blobAEAD, blobKey, aad, plain)
	if err != nil {
		return err
	}
	objKey := "blobs/" + sha256Hex + ".enc"
	if mb.SupportsCAS() {
		if _, err := mb.PutIfMatch(ctx, objKey, ct, ""); err != nil && !errors.Is(err, mailbox.ErrPreconditionFailed) {
			return err
		}
	} else {
		if _, err := mb.Put(ctx, objKey, ct); err != nil {
			return err
		}
	}
	e.mu.Lock()
	e.markBlobUploadedLocked(sha256Hex)
	e.mu.Unlock()
	return nil
}

// DownloadBlob fetches blobs/<sha256Hex>.enc from the mailbox, decrypts it with subkeys.BlobKey
// (AAD = spaceID|blob|sha256Hex, with same-key epoch lookback), and verifies its SHA-256 digest.
func (e *Engine) DownloadBlob(ctx context.Context, sha256Hex string) ([]byte, error) {
	sha256Hex = strings.ToLower(strings.TrimSpace(sha256Hex))
	if !isValidHex64(sha256Hex) {
		return nil, fmt.Errorf("sync: invalid blob sha256 %q", sha256Hex)
	}
	e.mu.RLock()
	if !e.enabled || e.mb == nil || e.meta == nil || e.subkeys == nil || len(e.subkeys.BlobKey) != 32 {
		e.mu.RUnlock()
		return nil, errors.New("同步未启用")
	}
	mb := e.mb
	meta := *e.meta
	blobKey := append([]byte(nil), e.subkeys.BlobKey...)
	blobAEAD := e.subkeys.BlobAEAD
	epochKey := append([]byte(nil), e.epochKey...)
	e.mu.RUnlock()

	objKey := "blobs/" + sha256Hex + ".enc"
	ct, _, err := mb.Get(ctx, objKey)
	if err != nil {
		return nil, err
	}
	aad := []byte(meta.SpaceID + "|blob|" + sha256Hex)
	plain, dErr := decryptRawAESGCMWithAEAD(blobAEAD, blobKey, aad, ct)
	if dErr != nil && len(epochKey) == 32 {
		minEpoch := meta.GroupEpoch - sameKeyEpochLookback
		if minEpoch < 1 {
			minEpoch = 1
		}
		for ep := meta.GroupEpoch - 1; ep >= minEpoch; ep-- {
			epSub, sErr := DeriveEpochSubkeys(epochKey, meta.SpaceID, ep)
			if sErr != nil {
				continue
			}
			if pt, okErr := decryptRawAESGCMWithAEAD(epSub.BlobAEAD, epSub.BlobKey, aad, ct); okErr == nil {
				plain = pt
				dErr = nil
				break
			}
		}
	}
	if dErr != nil {
		return nil, fmt.Errorf("sync: decrypt blob %s failed: %w", sha256Hex, dErr)
	}
	sum := sha256.Sum256(plain)
	if got := hex.EncodeToString(sum[:]); got != sha256Hex {
		return nil, fmt.Errorf("sync: decrypted blob sha256 mismatch: want %s got %s", sha256Hex, got)
	}
	return plain, nil
}

// sanitizeAttachmentIDSegment normalizes an attachment TaskID or ID using sanitizeTaskDirName
// (strictly [a-zA-Z0-9_-]), falling back when the raw input is empty or contains only disallowed characters.
func sanitizeAttachmentIDSegment(raw, fallback string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback
	}
	cleaned := sanitizeTaskDirName(trimmed)
	if cleaned == "" || (cleaned == "task" && strings.Trim(trimmed, "._ ") != "task") {
		return fallback
	}
	return cleaned
}

// sanitizeAttachmentFileName strips volume names and any '/' or '\' path segments from an
// attachment filename and rejects empty, ".", "..", or separator/control-bearing names.
func sanitizeAttachmentFileName(name string) string {
	raw := strings.TrimSpace(name)
	if vol := filepath.VolumeName(raw); vol != "" {
		raw = strings.TrimPrefix(raw, vol)
	}
	if len(raw) >= 2 && ((raw[0] >= 'a' && raw[0] <= 'z') || (raw[0] >= 'A' && raw[0] <= 'Z')) && raw[1] == ':' {
		raw = raw[2:]
	}
	raw = strings.ReplaceAll(raw, "\\", "/")
	raw = strings.TrimRight(raw, "/")
	if idx := strings.LastIndexByte(raw, '/'); idx >= 0 {
		raw = raw[idx+1:]
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "." || raw == ".." ||
		strings.ContainsAny(raw, `/\:`+"\x00") ||
		filepath.VolumeName(raw) != "" {
		return "attachment.bin"
	}
	return raw
}

// EnsureAttachmentLocal ensures a task attachment exists locally on disk.
// If the local file is missing and att.BlobSHA256 is set, it downloads and decrypts the blob
// atomically into destPath and updates task_attachments.stored_path in SQLite.
func (e *Engine) EnsureAttachmentLocal(ctx context.Context, att domain.Attachment, destPath string) (string, error) {
	if p := strings.TrimSpace(att.StoredPath); p != "" {
		if info, err := os.Stat(p); err == nil && info.Mode().IsRegular() {
			return p, nil
		}
	}
	blobHash := strings.ToLower(strings.TrimSpace(att.BlobSHA256))
	destPath = strings.TrimSpace(destPath)
	if destPath == "" && e.store != nil {
		safeName := sanitizeAttachmentFileName(att.Name)
		safeTask := sanitizeAttachmentIDSegment(att.TaskID, "misc")
		safeID := sanitizeAttachmentIDSegment(att.ID, "att")
		baseDir := filepath.Clean(filepath.Join(e.store.RootDir(), "attachments"))
		destPath = filepath.Clean(filepath.Join(baseDir, safeTask, safeID+"_"+safeName))
		if !strings.HasPrefix(destPath, baseDir+string(filepath.Separator)) {
			return "", fmt.Errorf("sync: attachment destination escapes attachments dir: %q", destPath)
		}
	}
	if destPath == "" {
		return "", errors.New("sync: attachment destination path is empty")
	}
	if blobHash != "" {
		if info, err := os.Stat(destPath); err == nil && info.Mode().IsRegular() {
			if existingBytes, rErr := os.ReadFile(destPath); rErr == nil {
				sum := sha256.Sum256(existingBytes)
				if hex.EncodeToString(sum[:]) == blobHash {
					if e.store != nil && att.ID != "" {
						_ = e.store.UpdateAttachmentStoredPath(ctx, att.ID, destPath)
					}
					return destPath, nil
				}
			}
		}
	}
	if blobHash == "" {
		return "", errors.New("附件本地文件不存在且缺少远端加密 Blob 哈希")
	}
	plain, err := e.DownloadBlob(ctx, blobHash)
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(destPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmpFile, err := os.CreateTemp(dir, ".att-dl-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := func() { _ = os.Remove(tmpPath) }
	if _, err := tmpFile.Write(plain); err != nil {
		_ = tmpFile.Close()
		cleanupTmp()
		return "", err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		cleanupTmp()
		return "", err
	}
	if err := tmpFile.Close(); err != nil {
		cleanupTmp()
		return "", err
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		// On Windows os.Rename may fail if destPath already exists; remove stale target and retry once.
		_ = os.Remove(destPath)
		if rErr := os.Rename(tmpPath, destPath); rErr != nil {
			cleanupTmp()
			return "", rErr
		}
	}
	if e.store != nil && att.ID != "" {
		if err := e.store.UpdateAttachmentStoredPath(ctx, att.ID, destPath); err != nil {
			return destPath, err
		}
	}
	return destPath, nil
}

func (e *Engine) triggerAsyncAttachmentBlobUpload(ctx context.Context) {
	if e.store == nil || e.closed.Load() {
		return
	}
	if !e.blobUploadInFlight.CompareAndSwap(false, true) {
		return
	}
	e.mu.RLock()
	enabled := e.enabled && e.mb != nil && e.meta != nil && e.subkeys != nil
	mb := e.mb
	maxAgeDays := e.cfg.AttachmentMaxAgeDay
	seeded := e.uploadedBlobsSeeded
	e.mu.RUnlock()
	if !enabled {
		e.blobUploadInFlight.Store(false)
		return
	}
	if maxAgeDays <= 0 {
		maxAgeDays = domain.DefaultAttachmentAgeDays
	}
	atts, err := e.store.ListUploadableAttachments(ctx, maxAgeDays, maxAttachmentBlobUploadBytes)
	if err != nil || len(atts) == 0 {
		e.blobUploadInFlight.Store(false)
		return
	}
	now := e.nowFn()
	var pending []domain.Attachment
	seenHash := make(map[string]bool, len(atts))
	e.mu.RLock()
	for _, att := range atts {
		h := strings.ToLower(strings.TrimSpace(att.BlobSHA256))
		if !isValidHex64(h) || seenHash[h] || e.uploadedBlobs[h] {
			continue
		}
		if retryAt, ok := e.uploadedBlobRetryAfter[h]; ok && now.Before(retryAt) {
			continue
		}
		seenHash[h] = true
		pending = append(pending, att)
	}
	e.mu.RUnlock()
	if len(pending) == 0 {
		e.blobUploadInFlight.Store(false)
		return
	}
	go func(items []domain.Attachment, needSeed bool) {
		defer e.blobUploadInFlight.Store(false)
		bgCtx, cancel := context.WithTimeout(e.lifecycleCtx(), 2*time.Minute)
		defer cancel()
		if needSeed && mb != nil {
			if existing, lErr := mb.List(bgCtx, "blobs/"); lErr == nil {
				e.mu.Lock()
				if e.uploadedBlobs == nil {
					e.uploadedBlobs = make(map[string]bool)
				}
				for _, b := range existing {
					if len(e.uploadedBlobs) >= maxUploadedBlobsCache {
						break
					}
					bh := strings.ToLower(strings.TrimSuffix(filepath.Base(b.Key), ".enc"))
					if isValidHex64(bh) {
						e.uploadedBlobs[bh] = true
					}
				}
				e.uploadedBlobsSeeded = true
				e.mu.Unlock()
			}
		}
		workers := blobUploadWorkers
		if workers > len(items) {
			workers = len(items)
		}
		var nextIdx atomic.Int64
		var wg sync.WaitGroup
		wg.Add(workers)
		for w := 0; w < workers; w++ {
			go func() {
				defer wg.Done()
				for {
					idx := int(nextIdx.Add(1) - 1)
					if idx >= len(items) || e.closed.Load() || bgCtx.Err() != nil {
						return
					}
					att := items[idx]
					h := strings.ToLower(strings.TrimSpace(att.BlobSHA256))
					e.mu.RLock()
					already := e.uploadedBlobs[h]
					e.mu.RUnlock()
					if already {
						continue
					}
					info, sErr := os.Stat(att.StoredPath)
					if sErr != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxAttachmentBlobUploadBytes {
						continue
					}
					plain, rErr := os.ReadFile(att.StoredPath)
					if rErr != nil || int64(len(plain)) > maxAttachmentBlobUploadBytes {
						continue
					}
					// Best-effort upload; errors back off per hash for 5m so failed blobs never hammer the mailbox.
					if uErr := e.UploadBlob(bgCtx, h, plain); uErr != nil {
						e.mu.Lock()
						e.markBlobRetryAfterLocked(h, e.nowFn().Add(5*time.Minute))
						e.mu.Unlock()
					}
				}
			}()
		}
		wg.Wait()
	}(pending, !seeded)
}

func isBackfillEligibleTaskStatus(st domain.TaskStatus) bool {
	switch st {
	case domain.StatusRunning, domain.StatusNeedsMe, domain.StatusReview,
		domain.StatusPaused, domain.StatusShelved, domain.StatusDone,
		domain.StatusFailed, domain.StatusCancelled:
		return true
	default:
		return false
	}
}

// isTaskBlobRetentionActive returns true when a task should retain cloud-synced SourceMedia,
// screen, and steps blobs in the Relay mailbox. Archived/cancelled tasks and Done tasks older
// than 7 days rely on local cache + on-demand DingTalk/Yunxiao/peer fetch instead of consuming
// permanent cloud quota.
func isTaskBlobRetentionActive(t domain.Task, now time.Time) bool {
	switch t.Status {
	case domain.StatusArchived, domain.StatusCancelled:
		return false
	case domain.StatusDone:
		var ref time.Time
		if t.CompletedAt != nil && !t.CompletedAt.IsZero() {
			ref = *t.CompletedAt
		} else if !t.UpdatedAt.IsZero() {
			ref = t.UpdatedAt
		} else {
			ref = t.CreatedAt
		}
		if !ref.IsZero() && now.Sub(ref) > archivalBlobRetentionAge {
			return false
		}
		return true
	default:
		return true
	}
}

// reclaimArchivedTaskBlobs clears cloud blob references (SourceMedia.BlobSHA256, ScreenBlobSHA256,
// StepsBlobSHA256) on archived/cancelled tasks and old (>7d) done tasks so Orphan Blob GC can
// reclaim cloud quota without removing LocalPath or external RemoteID/RemoteURL metadata.
func (e *Engine) reclaimArchivedTaskBlobs(ctx context.Context) int {
	if e.store == nil || e.closed.Load() {
		return 0
	}
	tasks, err := e.store.ListTasksLight(ctx)
	if err != nil || len(tasks) == 0 {
		return 0
	}
	now := e.nowFn().UTC()
	reclaimedTasks := 0
	for _, t := range tasks {
		if ctx.Err() != nil {
			break
		}
		if isTaskBlobRetentionActive(t, now) {
			continue
		}
		hasRef := strings.TrimSpace(t.ScreenBlobSHA256) != "" || strings.TrimSpace(t.StepsBlobSHA256) != "" || strings.TrimSpace(t.DiffsBlobSHA256) != ""
		if !hasRef {
			for _, sm := range t.SourceMedia {
				if strings.TrimSpace(sm.BlobSHA256) != "" {
					hasRef = true
					break
				}
			}
		}
		if !hasRef {
			continue
		}
		changed := false
		_, uErr := e.store.UpdateTaskQuiet(ctx, t.ID, func(cur *domain.Task) (bool, error) {
			if isTaskBlobRetentionActive(*cur, now) {
				return false, nil
			}
			localChanged := false
			if strings.TrimSpace(cur.ScreenBlobSHA256) != "" {
				cur.ScreenBlobSHA256 = ""
				localChanged = true
			}
			if strings.TrimSpace(cur.StepsBlobSHA256) != "" {
				cur.StepsBlobSHA256 = ""
				localChanged = true
			}
			if strings.TrimSpace(cur.DiffsBlobSHA256) != "" {
				cur.DiffsBlobSHA256 = ""
				localChanged = true
			}
			for i := range cur.SourceMedia {
				if strings.TrimSpace(cur.SourceMedia[i].BlobSHA256) != "" {
					cur.SourceMedia[i].BlobSHA256 = ""
					localChanged = true
				}
			}
			changed = localChanged
			return localChanged, nil
		})
		if uErr == nil && changed {
			reclaimedTasks++
		}
	}
	return reclaimedTasks
}

func (e *Engine) shouldSkipOversizedBackfill(key string) bool {
	e.mu.RLock()
	exp, ok := e.backfillOversizedSkip[key]
	e.mu.RUnlock()
	return ok && e.nowFn().Before(exp)
}

func (e *Engine) markOversizedBackfillSkip(key string) {
	now := e.nowFn()
	until := now.Add(backfillOversizedCooldown)
	e.mu.Lock()
	if e.backfillOversizedSkip == nil {
		e.backfillOversizedSkip = make(map[string]time.Time)
	}
	if len(e.backfillOversizedSkip) >= maxUploadedBlobsCache {
		for k, exp := range e.backfillOversizedSkip {
			if !now.Before(exp) {
				delete(e.backfillOversizedSkip, k)
			}
		}
		if len(e.backfillOversizedSkip) >= maxUploadedBlobsCache {
			e.backfillOversizedSkip = make(map[string]time.Time, 64)
		}
	}
	e.backfillOversizedSkip[key] = until
	e.mu.Unlock()
}

func (e *Engine) triggerAsyncTaskBlobBackfill(ctx context.Context) {
	if e.store == nil || e.closed.Load() {
		return
	}
	if !e.taskBlobBackfillInFlight.CompareAndSwap(false, true) {
		return
	}
	e.mu.RLock()
	enabled := e.enabled && e.mb != nil && e.meta != nil && e.subkeys != nil
	e.mu.RUnlock()
	if !enabled {
		e.taskBlobBackfillInFlight.Store(false)
		return
	}
	go func() {
		defer e.taskBlobBackfillInFlight.Store(false)
		bgCtx, cancel := context.WithTimeout(e.lifecycleCtx(), 2*time.Minute)
		defer cancel()
		_ = e.BackfillTaskBlobs(bgCtx)
	}()
}

// BackfillTaskBlobs scans local tasks and best-effort uploads missing SourceMedia file blobs,
// gzipped terminal screen blobs (ScreenBlobSHA256), and gzipped execution steps blobs (StepsBlobSHA256),
// and backfills OwnerHostID/OwnerHostName on pre-existing local non-inbox tasks with local execution artifacts,
// persisting changes via UpdateTaskQuiet so CRDT sync distributes them cross-device.
// Bounded to 4 concurrent workers, 10MB per compressed screen/steps blob, 20MB per SourceMedia file,
// and capped per cycle to avoid flooding the mailbox.
func (e *Engine) BackfillTaskBlobs(ctx context.Context) int {
	if e.store == nil || e.closed.Load() {
		return 0
	}
	e.mu.RLock()
	enabled := e.enabled && e.mb != nil && e.meta != nil && e.subkeys != nil
	selfHostID := strings.TrimSpace(e.hostID)
	selfHostName := strings.TrimSpace(e.hostName)
	e.mu.RUnlock()
	if !enabled {
		return 0
	}
	if selfHostName == "" {
		selfHostName = selfHostID
	}
	tasks, err := e.store.ListTasksLight(ctx)
	if err != nil || len(tasks) == 0 {
		return 0
	}

	type backfillCand struct {
		task               domain.Task
		candMedia          bool
		candScreen         bool
		candSteps          bool
		candOwner          bool
		hasInlineArtifacts bool
		skippedByCooldown  bool
	}
	type backfillJob struct {
		taskID      string
		needMedia   bool
		needScreen  bool
		needSteps   bool
		needOwner   bool
		sourceMedia []domain.SourceMedia
	}

	e.mu.RLock()
	negProbeSnap := make(map[string]int64, len(e.backfillNegProbe))
	for k, v := range e.backfillNegProbe {
		negProbeSnap[k] = v
	}
	e.mu.RUnlock()

	var (
		candidates      []backfillCand
		screenProbeIDs  []string
		stepsProbeIDs   []string
		runtimeProbeIDs []string
		newNegProbes    map[string]int64
	)
	recordNeg := func(t domain.Task) {
		if t.Status == domain.StatusRunning {
			return
		}
		if newNegProbes == nil {
			newNegProbes = make(map[string]int64, 16)
		}
		newNegProbes[t.ID] = t.UpdatedAt.UnixNano()
	}

	nowBackfill := e.nowFn().UTC()
	for _, t := range tasks {
		if t.Status != domain.StatusRunning {
			if prevUpd, ok := negProbeSnap[t.ID]; ok && prevUpd == t.UpdatedAt.UnixNano() {
				continue
			}
		}
		retainBlobs := isTaskBlobRetentionActive(t, nowBackfill)
		candMedia := false
		if retainBlobs {
			for _, sm := range t.SourceMedia {
				if strings.TrimSpace(sm.LocalPath) != "" && strings.TrimSpace(sm.BlobSHA256) == "" {
					candMedia = true
					break
				}
			}
		}
		eligible := isBackfillEligibleTaskStatus(t.Status)
		screenCooldown := eligible && retainBlobs && strings.TrimSpace(t.ScreenBlobSHA256) == "" && e.shouldSkipOversizedBackfill("screen:"+t.ID)
		stepsCooldown := eligible && retainBlobs && strings.TrimSpace(t.StepsBlobSHA256) == "" && e.shouldSkipOversizedBackfill("steps:"+t.ID)
		skippedByCooldown := screenCooldown || stepsCooldown
		candScreen := eligible && retainBlobs && strings.TrimSpace(t.ScreenBlobSHA256) == "" && !screenCooldown
		candSteps := eligible && retainBlobs && strings.TrimSpace(t.StepsBlobSHA256) == "" && !stepsCooldown
		candOwner := eligible && strings.TrimSpace(t.OwnerHostID) == "" && selfHostID != ""
		if !candMedia && !candScreen && !candSteps && !candOwner {
			if !skippedByCooldown {
				recordNeg(t)
			}
			continue
		}
		hasInline := strings.TrimSpace(t.SessionID) != "" ||
			strings.TrimSpace(t.OrcaSessionID) != "" ||
			strings.TrimSpace(t.OrcaPaneKey) != "" ||
			strings.TrimSpace(t.WorkspacePath) != ""
		if candScreen || (candOwner && !hasInline) {
			screenProbeIDs = append(screenProbeIDs, t.ID)
		}
		if candSteps {
			stepsProbeIDs = append(stepsProbeIDs, t.ID)
		}
		if candOwner && !hasInline {
			runtimeProbeIDs = append(runtimeProbeIDs, t.ID)
		}
		candidates = append(candidates, backfillCand{
			task:               t,
			candMedia:          candMedia,
			candScreen:         candScreen,
			candSteps:          candSteps,
			candOwner:          candOwner,
			hasInlineArtifacts: hasInline,
			skippedByCooldown:  skippedByCooldown,
		})
	}

	var hasScreenMap, hasStepsMap, hasRuntimeMap map[string]bool
	if len(screenProbeIDs) > 0 {
		hasScreenMap, _ = e.store.ListTaskIDsWithScreens(ctx, screenProbeIDs)
	}
	if len(stepsProbeIDs) > 0 {
		hasStepsMap, _ = e.store.ListTaskIDsWithSteps(ctx, stepsProbeIDs)
	}
	if len(runtimeProbeIDs) > 0 {
		hasRuntimeMap, _ = e.store.ListTaskIDsWithLocalRuntime(ctx, runtimeProbeIDs)
	}

	var jobs []backfillJob
	for _, cand := range candidates {
		if len(jobs) >= maxTaskBlobBackfillPerCycle {
			break
		}
		t := cand.task
		needMedia := false
		if cand.candMedia {
			for _, sm := range t.SourceMedia {
				lp := strings.TrimSpace(sm.LocalPath)
				if lp != "" && strings.TrimSpace(sm.BlobSHA256) == "" {
					if info, sErr := os.Stat(lp); sErr == nil && info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= maxSourceMediaBlobUploadBytes {
						needMedia = true
						break
					}
				}
			}
		}
		needScreen := cand.candScreen && hasScreenMap[t.ID]
		needSteps := cand.candSteps && hasStepsMap[t.ID]
		needOwner := false
		if cand.candOwner {
			needOwner = cand.hasInlineArtifacts || hasScreenMap[t.ID] || hasRuntimeMap[t.ID]
		}
		if !needMedia && !needScreen && !needSteps && !needOwner {
			if !cand.skippedByCooldown {
				recordNeg(t)
			}
			continue
		}
		jobs = append(jobs, backfillJob{
			taskID:      t.ID,
			needMedia:   needMedia,
			needScreen:  needScreen,
			needSteps:   needSteps,
			needOwner:   needOwner,
			sourceMedia: t.SourceMedia,
		})
	}

	if len(newNegProbes) > 0 {
		e.mu.Lock()
		if e.backfillNegProbe == nil {
			e.backfillNegProbe = make(map[string]int64, len(newNegProbes))
		}
		if len(e.backfillNegProbe)+len(newNegProbes) > 8192 {
			e.backfillNegProbe = make(map[string]int64, len(newNegProbes))
		}
		for k, v := range newNegProbes {
			e.backfillNegProbe[k] = v
		}
		e.mu.Unlock()
	}

	if len(jobs) == 0 {
		return 0
	}

	workers := taskBlobBackfillWorkers
	if workers > len(jobs) {
		workers = len(jobs)
	}
	var nextIdx atomic.Int64
	var updatedCount atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for {
				idx := int(nextIdx.Add(1) - 1)
				if idx >= len(jobs) || e.closed.Load() || ctx.Err() != nil {
					return
				}
				job := jobs[idx]
				var mediaHashes map[string]string
				if job.needMedia {
					for _, sm := range job.sourceMedia {
						lp := strings.TrimSpace(sm.LocalPath)
						if lp == "" || strings.TrimSpace(sm.BlobSHA256) != "" {
							continue
						}
						info, sErr := os.Stat(lp)
						if sErr != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxSourceMediaBlobUploadBytes {
							continue
						}
						raw, rErr := os.ReadFile(lp)
						if rErr != nil || len(raw) == 0 || int64(len(raw)) > maxSourceMediaBlobUploadBytes {
							continue
						}
						sum := sha256.Sum256(raw)
						shaHex := hex.EncodeToString(sum[:])
						if e.shouldSkipBlobUpload(shaHex) {
							if e.isBlobAlreadyUploaded(shaHex) {
								if mediaHashes == nil {
									mediaHashes = make(map[string]string)
								}
								mediaHashes[sourceMediaMatchKey(sm)] = shaHex
							}
							continue
						}
						if uErr := e.UploadBlob(ctx, shaHex, raw); uErr != nil {
							e.mu.Lock()
							e.markBlobRetryAfterLocked(shaHex, e.nowFn().Add(5*time.Minute))
							e.mu.Unlock()
							continue
						}
						if mediaHashes == nil {
							mediaHashes = make(map[string]string)
						}
						mediaHashes[sourceMediaMatchKey(sm)] = shaHex
					}
				}

				var screenSHA string
				if job.needScreen {
					if scr, sErr := e.store.GetTaskScreen(ctx, job.taskID); sErr == nil && strings.TrimSpace(scr) != "" {
						if gz, gErr := gzipCompressBytes([]byte(scr)); gErr == nil && len(gz) > 0 {
							if len(gz) > maxTaskBlobUploadBytes {
								e.markOversizedBackfillSkip("screen:" + job.taskID)
							} else {
								sum := sha256.Sum256(gz)
								shaHex := hex.EncodeToString(sum[:])
								if e.isBlobAlreadyUploaded(shaHex) {
									screenSHA = shaHex
								} else if !e.shouldSkipBlobUpload(shaHex) {
									if uErr := e.UploadBlob(ctx, shaHex, gz); uErr == nil {
										screenSHA = shaHex
									} else {
										e.mu.Lock()
										e.markBlobRetryAfterLocked(shaHex, e.nowFn().Add(5*time.Minute))
										e.mu.Unlock()
									}
								}
							}
						}
					}
				}

				var stepsSHA string
				if job.needSteps {
					if steps, stErr := e.store.ListSteps(ctx, job.taskID, 120); stErr == nil && len(steps) > 0 {
						if rawSteps, mErr := json.Marshal(steps); mErr == nil && len(rawSteps) > 0 {
							if gz, gErr := gzipCompressBytes(rawSteps); gErr == nil && len(gz) > 0 {
								if len(gz) > maxTaskBlobUploadBytes {
									e.markOversizedBackfillSkip("steps:" + job.taskID)
								} else {
									sum := sha256.Sum256(gz)
									shaHex := hex.EncodeToString(sum[:])
									if e.isBlobAlreadyUploaded(shaHex) {
										stepsSHA = shaHex
									} else if !e.shouldSkipBlobUpload(shaHex) {
										if uErr := e.UploadBlob(ctx, shaHex, gz); uErr == nil {
											stepsSHA = shaHex
										} else {
											e.mu.Lock()
											e.markBlobRetryAfterLocked(shaHex, e.nowFn().Add(5*time.Minute))
											e.mu.Unlock()
										}
									}
								}
							}
						}
					}
				}

				if len(mediaHashes) == 0 && screenSHA == "" && stepsSHA == "" && !job.needOwner {
					continue
				}
				changed := false
				_, uErr := e.store.UpdateTaskQuiet(ctx, job.taskID, func(cur *domain.Task) (bool, error) {
					if len(mediaHashes) > 0 && len(cur.SourceMedia) > 0 {
						for i := range cur.SourceMedia {
							if strings.TrimSpace(cur.SourceMedia[i].BlobSHA256) != "" {
								continue
							}
							if h, ok := mediaHashes[sourceMediaMatchKey(cur.SourceMedia[i])]; ok && h != "" {
								cur.SourceMedia[i].BlobSHA256 = h
								changed = true
							}
						}
					}
					if screenSHA != "" && strings.TrimSpace(cur.ScreenBlobSHA256) == "" {
						cur.ScreenBlobSHA256 = screenSHA
						changed = true
					}
					if stepsSHA != "" && strings.TrimSpace(cur.StepsBlobSHA256) == "" {
						cur.StepsBlobSHA256 = stepsSHA
						changed = true
					}
					if job.needOwner && strings.TrimSpace(cur.OwnerHostID) == "" && selfHostID != "" {
						cur.OwnerHostID = selfHostID
						cur.OwnerHostName = selfHostName
						changed = true
					}
					return changed, nil
				})
				if uErr == nil && changed {
					updatedCount.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	return int(updatedCount.Load())
}

func sourceMediaMatchKey(sm domain.SourceMedia) string {
	if id := strings.TrimSpace(sm.ID); id != "" {
		return "id:" + id
	}
	if rid := strings.TrimSpace(sm.RemoteID); rid != "" {
		return "rid:" + rid
	}
	return "lp:" + strings.TrimSpace(sm.LocalPath)
}

func (e *Engine) isBlobAlreadyUploaded(shaHex string) bool {
	e.mu.RLock()
	ok := e.uploadedBlobs[shaHex]
	e.mu.RUnlock()
	return ok
}

func (e *Engine) shouldSkipBlobUpload(shaHex string) bool {
	now := e.nowFn()
	e.mu.RLock()
	if e.uploadedBlobs[shaHex] {
		e.mu.RUnlock()
		return true
	}
	retryAt, hasRetry := e.uploadedBlobRetryAfter[shaHex]
	e.mu.RUnlock()
	return hasRetry && now.Before(retryAt)
}

// pullRemoteQuick performs a best-effort bounded remote pull without blocking on a busy SyncOnce.
func (e *Engine) pullRemoteQuick(ctx context.Context, timeout time.Duration) {
	e.mu.RLock()
	ready := e.enabled && e.mb != nil && e.meta != nil && e.subkeys != nil && e.state != "clone_conflict" && e.state != "upgrade_required"
	e.mu.RUnlock()
	if !ready {
		return
	}
	pullCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if !e.syncRunMu.TryLock() {
			return
		}
		defer e.syncRunMu.Unlock()
		if summary, err := e.pullRemoteHosts(pullCtx); err == nil && summary.Applied > 0 {
			e.notifyRemoteChanges(pullCtx, summary)
		}
	}()
	select {
	case <-done:
	case <-pullCtx.Done():
	}
}

// HandoffTaskToLocal restores the task's latest encrypted workspace delta into an isolated local worktree
// without dirtying the primary working tree, and binds ownership to this host (§5.4).
func (e *Engine) HandoffTaskToLocal(ctx context.Context, taskID string) (string, string, error) {
	// Best-effort quick pull (2s timeout) so we see the latest task status and DeltaBlobSHA256 before handoff.
	e.pullRemoteQuick(ctx, 2*time.Second)

	t, err := e.store.GetTask(ctx, taskID)
	if err != nil || t == nil {
		return "", "", errors.New("任务不存在")
	}
	// If already owned by this host, return current workspace/context without touching the live task lease.
	if t.OwnerHostID != "" && t.OwnerHostID == e.SelfHostID() {
		return t.WorkspacePath, t.HandoffContext, nil
	}
	syncKey := TaskSyncKey(*t)
	leaseTok, acquired, lErr := e.AcquireLease(ctx, "task:"+syncKey, "handoff:"+t.ID, 60*time.Second)
	if !acquired {
		return "", "", fmt.Errorf("该任务正在其他主机执行，请先暂停原主机后再接管 (%v)", lErr)
	}
	if leaseTok != nil {
		defer func() {
			relCtx, relCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer relCancel()
			_ = e.ReleaseLease(relCtx, leaseTok)
		}()
	}
	runs, err := e.store.ListTaskRunsBySyncKey(ctx, syncKey)
	if err != nil {
		return "", "", err
	}

	var latestRun *domain.TaskRunProjection
	handoffCtx := t.HandoffContext
	for i := range runs {
		if handoffCtx == "" && runs[i].HandoffContext != "" {
			handoffCtx = runs[i].HandoffContext
		}
		if latestRun == nil && runs[i].DeltaBlobSHA256 != "" && runs[i].RepoCanonicalID != "" {
			latestRun = &runs[i]
		}
	}
	if latestRun == nil && len(runs) > 0 {
		latestRun = &runs[0]
	}

	var worktreePath string
	var restoredRepoPath string
	if latestRun != nil {
		if latestRun.HandoffContext != "" {
			handoffCtx = latestRun.HandoffContext
		}
		if latestRun.DeltaBlobSHA256 != "" && latestRun.RepoCanonicalID != "" {
			mappings, _ := e.store.ListLocalRepoMappings(ctx)
			var localRepoPath string
			for _, mp := range mappings {
				if mp.RepoCanonicalID == latestRun.RepoCanonicalID {
					localRepoPath = mp.LocalPath
					break
				}
			}
			if localRepoPath == "" {
				return "", handoffCtx, fmt.Errorf("未找到逻辑仓库 %s 的本机映射目录，请先在「设置 → 多端同步」扫描本地仓库", latestRun.RepoName)
			}
			bundle, bErr := e.DownloadWorkspaceDelta(ctx, latestRun.DeltaBlobSHA256)
			if bErr != nil {
				return "", handoffCtx, fmt.Errorf("下载加密工作区增量包失败: %w", bErr)
			}
			wtDir := filepath.Join(e.store.RootDir(), "tasks", sanitizeTaskDirName(t.ID), "worktree")
			if err := ApplyWorkspaceDeltaInWorktree(ctx, localRepoPath, wtDir, bundle); err != nil {
				return "", handoffCtx, err
			}
			worktreePath = wtDir
			restoredRepoPath = localRepoPath
			_ = e.store.SaveTaskLocalRuntime(ctx, domain.TaskLocalRuntime{
				TaskID:        t.ID,
				RepoPath:      localRepoPath,
				WorkspacePath: wtDir,
				UpdatedAt:     e.nowFn().UTC(),
			})
		}
	}

	// For non-Git / folder-workspace tasks (or when peer had no Git delta), resolve the task's
	// local workspace by RepoLabel/RepoName match against local settings.Repos, falling back to
	// this machine's configured DefaultWorkspace so handed-off tasks never land in an unrelated workspace.
	var restoredRepoLabel string
	if restoredRepoPath == "" {
		if existingRP := strings.TrimSpace(t.RepoPath); existingRP != "" && existingRP != "__noncode__" {
			if fi, stErr := os.Stat(existingRP); stErr == nil && fi.IsDir() {
				restoredRepoPath = existingRP
			}
		}
		if restoredRepoPath == "" {
			if cfg, cErr := e.store.LoadSettings(ctx); cErr == nil {
				rawName := ""
				if latestRun != nil {
					rawName = strings.TrimSpace(latestRun.RepoName)
				}
				if rawName == "" {
					rawName = strings.TrimSpace(t.RepoLabel)
				}
				cleanName := strings.TrimSpace(strings.TrimSuffix(rawName, " / worktree"))
				if cleanName != "" && cleanName != "独立非代码目录" {
					for _, r := range cfg.Repos {
						rp := strings.TrimSpace(r.Path)
						if rp == "" {
							continue
						}
						if strings.EqualFold(strings.TrimSpace(r.Name), cleanName) || strings.EqualFold(filepath.Base(filepath.Clean(rp)), cleanName) {
							if fi, stErr := os.Stat(rp); stErr == nil && fi.IsDir() {
								restoredRepoPath = rp
								restoredRepoLabel = strings.TrimSpace(r.Name)
								if restoredRepoLabel == "" {
									restoredRepoLabel = filepath.Base(filepath.Clean(rp))
								}
								break
							}
						}
					}
				}
				if restoredRepoPath == "" {
					if dw := strings.TrimSpace(cfg.DefaultWorkspace); dw != "" && dw != "__noncode__" {
						if fi, stErr := os.Stat(dw); stErr == nil && fi.IsDir() {
							restoredRepoPath = dw
							for _, r := range cfg.Repos {
								if strings.EqualFold(filepath.Clean(strings.TrimSpace(r.Path)), filepath.Clean(dw)) && strings.TrimSpace(r.Name) != "" {
									restoredRepoLabel = strings.TrimSpace(r.Name)
									break
								}
							}
							if restoredRepoLabel == "" {
								restoredRepoLabel = filepath.Base(filepath.Clean(dw))
							}
						}
					}
				}
			}
		}
		if restoredRepoPath != "" {
			_ = e.store.SaveTaskLocalRuntime(ctx, domain.TaskLocalRuntime{
				TaskID:        t.ID,
				RepoPath:      restoredRepoPath,
				WorkspacePath: restoredRepoPath,
				UpdatedAt:     e.nowFn().UTC(),
			})
		}
	}

	// Ensure handed-off task always preserves a concise context summary even when peer prepare was skipped/non-git.
	if strings.TrimSpace(handoffCtx) == "" {
		var parts []string
		if s := strings.TrimSpace(t.Summary); s != "" {
			parts = append(parts, s)
		}
		if s := strings.TrimSpace(t.LatestProgress); s != "" && s != strings.TrimSpace(t.Summary) {
			parts = append(parts, s)
		}
		if s := strings.TrimSpace(t.Phase); s != "" {
			parts = append(parts, "阶段："+s)
		}
		handoffCtx = strings.Join(parts, "\n")
	}

	// Update task ownership & handoff context locally (syncs out as new HLC).
	if _, uErr := e.store.UpdateTask(ctx, t.ID, func(cur *domain.Task) (bool, error) {
		cur.OwnerHostID = e.SelfHostID()
		cur.OwnerHostName = e.SelfHostName()
		cur.TargetHostID = e.SelfHostID()
		if cur.Status == domain.StatusRunning || cur.Status == domain.StatusNeedsMe || cur.Status == domain.StatusQueued {
			cur.Status = domain.StatusPaused
			cur.ActiveRunID = ""
			cur.NeedsMeSince = nil
			cur.Stalled = false
		}
		if handoffCtx != "" {
			cur.HandoffContext = handoffCtx
		}
		if worktreePath != "" {
			cur.WorkspacePath = worktreePath
			cur.RepoPath = restoredRepoPath
			cur.UseWorktree = true
		} else if restoredRepoPath != "" {
			cur.RepoPath = restoredRepoPath
			cur.WorkspacePath = restoredRepoPath
			if restoredRepoLabel != "" && (strings.TrimSpace(cur.RepoLabel) == "" || strings.TrimSpace(cur.RepoLabel) == "独立非代码目录") {
				cur.RepoLabel = restoredRepoLabel
			}
		}
		return true, nil
	}); uErr != nil {
		return worktreePath, handoffCtx, fmt.Errorf("更新任务归属主机失败: %w", uErr)
	}
	e.NotifyLocalWrite()
	return worktreePath, handoffCtx, nil
}

// sanitizeTaskDirName mirrors scheduler.WorkspaceManager.TaskRoot's directory sanitization so
// handoff worktrees land at the exact canonical path tasks/<id>/worktree that PrepareWorkspace reuses.
func sanitizeTaskDirName(s string) string {
	var sb strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			sb.WriteRune(r)
		} else {
			sb.WriteByte('_')
		}
	}
	out := strings.Trim(sb.String(), "._ ")
	if out == "" || out == "." || out == ".." {
		return "task"
	}
	return out
}

// ScanLocalRepoMappings scans configured repos in AppSettings and records canonical Git remote mappings.
func (e *Engine) ScanLocalRepoMappings(ctx context.Context) (int, error) {
	cfg, err := e.store.LoadSettings(ctx)
	if err != nil {
		return 0, err
	}
	existingMappings, _ := e.store.ListLocalRepoMappings(ctx)
	wipByCID := make(map[string]string, len(existingMappings))
	for _, ex := range existingMappings {
		if ex.RepoCanonicalID != "" && ex.WIPBranchMode != "" {
			wipByCID[ex.RepoCanonicalID] = ex.WIPBranchMode
		}
	}
	count := 0
	for _, r := range cfg.Repos {
		if strings.TrimSpace(r.Path) == "" {
			continue
		}
		cid, name, _, gErr := DetectGitRepoIdentity(ctx, r.Path)
		if gErr != nil || cid == "" {
			continue
		}
		if r.Name != "" {
			name = r.Name
		}
		wipMode := domain.WIPModeOff
		if existingMode := wipByCID[cid]; existingMode != "" {
			wipMode = existingMode
		}
		if err := e.store.UpsertLocalRepoMapping(ctx, domain.LocalRepoMapping{
			RepoCanonicalID: cid,
			RepoName:        name,
			LocalPath:       r.Path,
			WIPBranchMode:   wipMode,
			UpdatedAt:       e.nowFn().UTC(),
		}); err == nil {
			count++
		}
	}
	return count, nil
}

// IngestHotOps applies ops pushed directly over LAN/Tailscale Connect peers (fast-path).
func (e *Engine) IngestHotOps(ctx context.Context, ops []domain.SyncOp) (int, error) {
	e.mu.RLock()
	selfID := e.hostID
	clk := e.clock
	e.mu.RUnlock()
	if clk == nil {
		return 0, errors.New("sync: clock not initialized")
	}
	validOps := make([]domain.SyncOp, 0, len(ops))
	for _, op := range ops {
		if op.HostID == selfID {
			continue
		}
		if drift, hErr := clk.Receive(op.HLC); hErr != nil || drift {
			continue
		}
		validOps = append(validOps, op)
	}
	summary, err := e.store.ApplyRemoteSyncOpsBatchDetailed(ctx, validOps)
	if err != nil {
		return summary.Applied, err
	}
	if summary.Applied > 0 {
		e.notifyRemoteChanges(ctx, summary)
	}
	return summary.Applied, nil
}

func (e *Engine) notifyRemoteChanges(ctx context.Context, summary store.RemoteSyncChangeSummary) {
	if summary.Applied <= 0 {
		return
	}
	if summary.SettingsChanged {
		e.mu.Lock()
		clear(e.remoteLeaseHolders)
		e.mu.Unlock()
		e.releaseDeferredWorkerLeasesAsync(ctx)
	}
	if e.emitFn != nil {
		if summary.TasksChanged || summary.SettingsChanged || summary.SplitJobsChanged {
			e.emitFn("state:changed", nil)
		}
		if summary.SettingsChanged {
			e.emitStatus(ctx)
		}
		if summary.AutomationsChanged {
			e.emitFn("automation:changed", nil)
		}
		if summary.CodeReviewsChanged {
			e.emitFn("codereview:changed", nil)
		}
		if summary.ChatsChanged {
			e.emitFn("chat:changed", nil)
		}
	}
	e.mu.RLock()
	cb := e.onRemoteChanges
	updateCb := e.onRemoteUpdateCommand
	selfHostID := e.hostID
	e.mu.RUnlock()
	if cb != nil {
		cb(ctx, summary)
	}
	if updateCb != nil && len(summary.RemoteUpdateCommands) > 0 && selfHostID != "" && e.store != nil {
		now := e.nowFn().UTC()
		baseCtx := ctx
		if baseCtx == nil {
			baseCtx = context.Background()
		}
		for _, cmd := range summary.RemoteUpdateCommands {
			reqID := strings.TrimSpace(cmd.RequestID)
			if reqID == "" || !strings.EqualFold(strings.TrimSpace(cmd.TargetHostID), selfHostID) {
				continue
			}
			if cmd.ExpiresAt.IsZero() || !now.Before(cmd.ExpiresAt.UTC()) {
				continue
			}
			wbKey := "self_update:" + reqID
			e.remoteUpdateMu.Lock()
			seen, hErr := e.store.HasWritebackKey(baseCtx, wbKey)
			if hErr != nil || seen {
				e.remoteUpdateMu.Unlock()
				continue
			}
			recErr := e.store.RecordWritebackSuccess(
				store.WithWriteOrigin(baseCtx, store.OriginRemoteSync),
				wbKey,
				"",
				domain.SourceLocal,
				reqID,
				cmd.TargetVersion,
			)
			e.remoteUpdateMu.Unlock()
			if recErr != nil {
				continue
			}
			cmdCopy := cmd
			go updateCb(context.WithoutCancel(baseCtx), cmdCopy)
		}
	}
}

// Status returns a live sanitized SyncStatus snapshot for Settings UI and Snapshot.
func (e *Engine) Status(ctx context.Context) *domain.SyncStatus {
	e.mu.RLock()
	st := &domain.SyncStatus{
		Enabled:           e.enabled,
		HostID:            e.hostID,
		HostName:          e.hostName,
		MailboxKind:       e.cfg.MailboxKind,
		MailboxReachable:  e.enabled && e.state != "offline" && e.state != "error",
		State:             e.state,
		LastError:         e.lastError,
		LastSyncAt:        e.lastSyncAt,
		CloneNotice:       e.cloneNotice,
		ClockSkewWarning:  e.clockSkewWarning,
		MailboxMigratedTo: e.migratedToURL,
	}
	if e.meta != nil {
		st.SpaceID = e.meta.SpaceID
		st.GroupEpoch = e.meta.GroupEpoch
	}
	if e.group != nil {
		st.Members = append([]domain.SyncGroupMember(nil), e.group.Members...)
	}
	for _, p := range e.peers {
		st.Peers = append(st.Peers, p)
	}
	if ext, ok := e.mb.(mailbox.ExtendedMailbox); ok {
		q := ext.LastQuota()
		st.UsedBytes = q.UsedBytes
		st.QuotaBytes = q.QuotaBytes
	}
	e.mu.RUnlock()

	memberOrigName := make(map[string]string, len(st.Members))
	for _, m := range st.Members {
		if hid := strings.ToLower(strings.TrimSpace(m.HostID)); hid != "" {
			if orig := strings.TrimSpace(m.HostName); orig != "" {
				memberOrigName[hid] = orig
			}
		}
	}

	if e.store != nil {
		execMode, execOrder := e.EffectiveExecPolicy(ctx)
		st.ExecMode = execMode
		if len(execOrder) > 0 {
			st.ExecHostOrder = execOrder
		}
		if execMode == domain.SyncExecModeOrdered || execMode == domain.SyncExecModeLeastBusy {
			if activeTarget, _ := e.SelectExecHostForWork(ctx, ""); activeTarget != "" {
				st.ActiveExecHostID = activeTarget
			}
		}
		st.PreferredExecHostID, st.PreferredExecHostOnline = e.PreferredExecHost(ctx)
		aliases := e.effectiveMemberAliases(ctx)
		if len(aliases) > 0 {
			st.MemberAliases = make(map[string]string, len(aliases))
			for k, v := range aliases {
				st.MemberAliases[k] = v
			}
		}
		if alias := resolveMemberAlias(aliases, st.HostID); alias != "" {
			st.HostName = alias
		}
		for i := range st.Members {
			if alias := resolveMemberAlias(aliases, st.Members[i].HostID); alias != "" {
				st.Members[i].CustomName = alias
			} else {
				st.Members[i].CustomName = ""
			}
		}
		for i := range st.Peers {
			if alias := resolveMemberAlias(aliases, st.Peers[i].HostID); alias != "" {
				st.Peers[i].HostName = alias
			} else if orig := memberOrigName[strings.ToLower(strings.TrimSpace(st.Peers[i].HostID))]; orig != "" && st.Peers[i].HostName != orig {
				st.Peers[i].HostName = orig
			}
		}

		seqBefore := e.store.MutationSeq()
		opsSeqBefore := e.store.SyncOpsSeq()
		e.statusCacheMu.Lock()
		hit := e.statusCacheValid && e.statusCacheMutationSeq == seqBefore && e.statusCacheSyncOpsSeq == opsSeqBefore
		if hit {
			st.PendingOps = e.statusCachePendingOps
			if len(e.statusCacheRepoMappings) > 0 {
				st.RepoMappings = append([]domain.LocalRepoMapping(nil), e.statusCacheRepoMappings...)
			}
		}
		e.statusCacheMu.Unlock()
		if !hit {
			pending, pErr := e.store.CountPendingSyncOps(ctx)
			mappings, mErr := e.store.ListLocalRepoMappings(ctx)
			if pErr == nil {
				st.PendingOps = pending
			}
			if mErr == nil {
				st.RepoMappings = mappings
			}
			if pErr == nil && mErr == nil && e.store.MutationSeq() == seqBefore && e.store.SyncOpsSeq() == opsSeqBefore {
				e.statusCacheMu.Lock()
				e.statusCacheValid = true
				e.statusCacheMutationSeq = seqBefore
				e.statusCacheSyncOpsSeq = opsSeqBefore
				e.statusCachePendingOps = pending
				if len(mappings) > 0 {
					e.statusCacheRepoMappings = append([]domain.LocalRepoMapping(nil), mappings...)
				} else {
					e.statusCacheRepoMappings = nil
				}
				e.statusCacheMu.Unlock()
			}
		}
	}
	sort.Slice(st.Peers, func(i, j int) bool { return st.Peers[i].HostID < st.Peers[j].HostID })
	return st
}

func (e *Engine) emitStatus(ctx context.Context) {
	if e.emitFn != nil {
		e.emitFn("sync:status", e.Status(ctx))
	}
}

func (e *Engine) emitMembersChanged(ctx context.Context) {
	e.mu.RLock()
	fn := e.onMembersChanged
	grp := e.group
	e.mu.RUnlock()
	if fn != nil && grp != nil {
		fn(ctx, *grp)
	}
}

func (e *Engine) effectiveMemberAliases(ctx context.Context) map[string]string {
	if e == nil || e.store == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cfg, err := e.store.LoadSettings(ctx)
	if err != nil || len(cfg.SyncMemberAliases) == 0 {
		return nil
	}
	out := make(map[string]string, len(cfg.SyncMemberAliases))
	for k, v := range cfg.SyncMemberAliases {
		hk := strings.TrimSpace(k)
		hv := strings.TrimSpace(v)
		if hk != "" && hv != "" {
			out[hk] = hv
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func resolveMemberAlias(aliases map[string]string, hostID string) string {
	if len(aliases) == 0 {
		return ""
	}
	hid := strings.TrimSpace(hostID)
	if hid == "" {
		return ""
	}
	if v, ok := aliases[hid]; ok {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	for k, v := range aliases {
		if strings.EqualFold(strings.TrimSpace(k), hid) {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

// SetMemberAlias sets or clears a custom display name for a Sync Space member (or self),
// persists it via per-member CRDT sync, refreshes self profile.enc when renaming self,
// wakes async sync, and returns the updated SyncStatus.
func (e *Engine) SetMemberAlias(ctx context.Context, targetHostID, customName string) (*domain.SyncStatus, error) {
	if e == nil || e.store == nil {
		return nil, errors.New("sync engine not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	target := strings.TrimSpace(targetHostID)
	if target == "" {
		return nil, errors.New("target hostId is required")
	}

	e.mu.RLock()
	var canonHostID string
	if e.group != nil {
		for _, m := range e.group.Members {
			if strings.EqualFold(strings.TrimSpace(m.HostID), target) {
				canonHostID = strings.TrimSpace(m.HostID)
				break
			}
		}
	}
	if canonHostID == "" && e.hostID != "" && strings.EqualFold(strings.TrimSpace(e.hostID), target) {
		canonHostID = strings.TrimSpace(e.hostID)
	}
	e.mu.RUnlock()

	if canonHostID == "" {
		return nil, fmt.Errorf("sync member %q not found in space", target)
	}

	if _, err := e.store.SetSyncMemberAlias(ctx, canonHostID, customName); err != nil {
		return nil, err
	}

	if strings.EqualFold(canonHostID, e.SelfHostID()) && !e.closed.Load() {
		go func() {
			if e.closed.Load() {
				return
			}
			pubCtx, cancel := context.WithTimeout(e.lifecycleCtx(), 10*time.Second)
			defer cancel()
			_ = e.publishProfileThrottled(pubCtx, true)
		}()
	}

	e.NotifyLocalWrite()
	if e.IsEnabled() {
		select {
		case e.wakeSyncCh <- struct{}{}:
		default:
		}
	}
	e.emitStatus(ctx)
	return e.Status(ctx), nil
}

func (e *Engine) isPeerOnlineLocked(hostID string) bool {
	if strings.EqualFold(strings.TrimSpace(hostID), strings.TrimSpace(e.hostID)) {
		return true
	}
	now := e.nowFn()
	if p, ok := e.peers[hostID]; ok {
		return p.Online && !p.LastHeartbeat.IsZero() && now.Sub(p.LastHeartbeat) <= peerOnlineWindow
	}
	for k, p := range e.peers {
		if strings.EqualFold(strings.TrimSpace(k), hostID) {
			return p.Online && !p.LastHeartbeat.IsZero() && now.Sub(p.LastHeartbeat) <= peerOnlineWindow
		}
	}
	return false
}

func (e *Engine) peerActiveRunsLocked(hostID string) int {
	if p, ok := e.peers[hostID]; ok {
		if p.ActiveRuns < 0 {
			return 0
		}
		return p.ActiveRuns
	}
	for k, p := range e.peers {
		if strings.EqualFold(strings.TrimSpace(k), hostID) {
			if p.ActiveRuns < 0 {
				return 0
			}
			return p.ActiveRuns
		}
	}
	return 0
}

func (e *Engine) selfActiveRuns(ctx context.Context) int {
	if e == nil {
		return 0
	}
	e.mu.RLock()
	selfHostID := strings.TrimSpace(e.hostID)
	fallback := e.lastSelfActiveRuns
	e.mu.RUnlock()
	if fallback < 0 {
		fallback = 0
	}
	if e.store == nil || selfHostID == "" {
		return fallback
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runs, err := e.store.ListActiveTaskRuns(ctx, 0)
	if err != nil {
		return fallback
	}
	now := e.nowFn().UTC()
	active := 0
	for _, r := range runs {
		if !strings.EqualFold(strings.TrimSpace(r.OwnerHostID), selfHostID) {
			continue
		}
		if !r.HeartbeatAt.IsZero() && now.Sub(r.HeartbeatAt) > 90*time.Second {
			continue
		}
		active++
	}
	return active
}

func (e *Engine) canonicalDesktopMemberLocked(rawHostID string) (string, bool) {
	target := strings.TrimSpace(rawHostID)
	if target == "" {
		return "", false
	}
	if e.group != nil {
		for _, m := range e.group.Members {
			if strings.EqualFold(strings.TrimSpace(m.HostID), target) {
				if m.Role == domain.SyncRoleMobileClient {
					return "", false
				}
				return strings.TrimSpace(m.HostID), true
			}
		}
	}
	if e.hostID != "" && strings.EqualFold(strings.TrimSpace(e.hostID), target) {
		return strings.TrimSpace(e.hostID), true
	}
	return "", false
}

func (e *Engine) onlineDesktopHostsSortedLocked() []string {
	seen := make(map[string]bool)
	online := make([]string, 0, 4)
	addIfOnline := func(hid string) {
		trimmed := strings.TrimSpace(hid)
		if trimmed == "" {
			return
		}
		key := strings.ToLower(trimmed)
		if seen[key] {
			return
		}
		seen[key] = true
		if e.isPeerOnlineLocked(trimmed) {
			online = append(online, trimmed)
		}
	}
	if e.group != nil {
		for _, m := range e.group.Members {
			if m.Role == domain.SyncRoleMobileClient {
				continue
			}
			addIfOnline(m.HostID)
		}
	}
	if e.hostID != "" {
		addIfOnline(e.hostID)
	}
	sort.Slice(online, func(i, j int) bool {
		return strings.ToLower(online[i]) < strings.ToLower(online[j])
	})
	return online
}

func parseASCIIUint64(s string) (uint64, bool) {
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func parseSlotTimestampSeq(s string) (uint64, bool) {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return 0, false
	}
	if t, err := time.Parse("2006-01-02T15:04", trimmed); err == nil {
		return uint64(t.Unix() / 60), true
	}
	if t, err := time.Parse("2006-01-02 15:04", trimmed); err == nil {
		return uint64(t.Unix() / 60), true
	}
	if t, err := time.Parse(time.RFC3339, trimmed); err == nil {
		if t.Second() == 0 {
			return uint64(t.Unix() / 60), true
		}
		return uint64(t.Unix()), true
	}
	if t, err := time.Parse("2006-01-02T15:04:05", trimmed); err == nil {
		if t.Second() == 0 {
			return uint64(t.Unix() / 60), true
		}
		return uint64(t.Unix()), true
	}
	if t, err := time.Parse("2006-01-02", trimmed); err == nil {
		return uint64(t.Unix() / 86400), true
	}
	return 0, false
}

// extractRoundRobinSequence extracts a monotonic integer sequence from structured workKeys
// (e.g. "cr:repo#307", "cr:repo:307:ps1", "auto:rule:2026-12-21T12:05", "auto:rule:12345",
// "worker:reminders:283456") so consecutive MRs/ticks rotate cleanly across online hosts.
func extractRoundRobinSequence(workKey string) (uint64, bool) {
	key := strings.TrimSpace(workKey)
	if key == "" {
		return 0, false
	}
	// 1. Embedded "#<digits>" (e.g., "cr:org/repo#307" or "cr:repo#307:ps2").
	if hashIdx := strings.LastIndexByte(key, '#'); hashIdx >= 0 && hashIdx+1 < len(key) {
		end := hashIdx + 1
		for end < len(key) && key[end] >= '0' && key[end] <= '9' {
			end++
		}
		if end > hashIdx+1 && (end == len(key) || key[end] == ':' || key[end] == '/' || key[end] == '-' || key[end] == '_') {
			if v, ok := parseASCIIUint64(key[hashIdx+1 : end]); ok {
				return v, true
			}
		}
	}
	// 2. CodeReview "cr:<repo>:<num>..." with a standalone numeric segment (e.g., "cr:repo:307:ps1").
	if strings.HasPrefix(key, "cr:") {
		parts := strings.Split(key[len("cr:"):], ":")
		for _, seg := range parts {
			if v, ok := parseASCIIUint64(strings.TrimSpace(seg)); ok {
				return v, true
			}
		}
	}
	// 3. Structured "<kind>:<name>:<slot>" (e.g., "auto:rule:2026-12-21T12:05", "auto:rule:12345", "worker:reminders:283456").
	if first := strings.IndexByte(key, ':'); first >= 0 {
		rest1 := key[first+1:]
		if second := strings.IndexByte(rest1, ':'); second >= 0 {
			slot := strings.TrimSpace(rest1[second+1:])
			if v, ok := parseASCIIUint64(slot); ok {
				return v, true
			}
			if v, ok := parseSlotTimestampSeq(slot); ok {
				return v, true
			}
		}
		// Fallback to trailing colon-delimited numeric segment (e.g., "auto:ns:rule:12345").
		if last := strings.LastIndexByte(key, ':'); last >= 0 && last+1 < len(key) {
			if v, ok := parseASCIIUint64(strings.TrimSpace(key[last+1:])); ok {
				return v, true
			}
		}
	}
	return 0, false
}

// EffectiveExecPolicy returns the canonical active execution policy mode and valid desktop host order
// for the current Sync Space (including backwards compatibility with legacy SyncPreferredExecHostID).
func (e *Engine) EffectiveExecPolicy(ctx context.Context) (mode string, order []string) {
	if e == nil || e.store == nil {
		return domain.SyncExecModeAuto, nil
	}
	e.mu.RLock()
	enabled := e.enabled
	e.mu.RUnlock()
	if !enabled {
		return domain.SyncExecModeAuto, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cfg, err := e.store.LoadSettings(ctx)
	if err != nil {
		return domain.SyncExecModeAuto, nil
	}

	rawMode := strings.TrimSpace(cfg.SyncExecMode)
	rawPref := strings.TrimSpace(cfg.SyncPreferredExecHostID)
	rawOrder := cfg.SyncExecHostOrder
	if rawMode == "" && rawPref != "" {
		mode = domain.SyncExecModeOrdered
		rawOrder = []string{rawPref}
	} else {
		mode = domain.NormalizeSyncExecMode(rawMode)
		if mode == domain.SyncExecModeOrdered && len(rawOrder) == 0 && rawPref != "" {
			rawOrder = []string{rawPref}
		}
	}

	e.mu.RLock()
	defer e.mu.RUnlock()
	if !e.enabled {
		return domain.SyncExecModeAuto, nil
	}

	if len(rawOrder) == 0 {
		return mode, nil
	}
	filtered := make([]string, 0, len(rawOrder))
	seen := make(map[string]bool, len(rawOrder))
	for _, raw := range rawOrder {
		canon, ok := e.canonicalDesktopMemberLocked(raw)
		if !ok {
			continue
		}
		key := strings.ToLower(canon)
		if seen[key] {
			continue
		}
		seen[key] = true
		filtered = append(filtered, canon)
	}
	if len(filtered) == 0 {
		return mode, nil
	}
	return mode, filtered
}

// SelectExecHostForWork deterministically picks the target online desktop host for workKey
// according to the space's EffectiveExecPolicy and reports whether this host should defer execution.
func (e *Engine) SelectExecHostForWork(ctx context.Context, workKey string) (targetHostID string, deferExec bool) {
	if e == nil || e.store == nil {
		return "", false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	mode, order := e.EffectiveExecPolicy(ctx)
	if mode == domain.SyncExecModeAuto {
		return "", false
	}

	var selfRuns int
	if mode == domain.SyncExecModeLeastBusy {
		selfRuns = e.selfActiveRuns(ctx)
	}

	e.mu.RLock()
	defer e.mu.RUnlock()
	if !e.enabled {
		return "", false
	}
	selfHostID := strings.TrimSpace(e.hostID)
	spaceID := ""
	if e.meta != nil {
		spaceID = strings.TrimSpace(e.meta.SpaceID)
	}
	online := e.onlineDesktopHostsSortedLocked()
	if len(online) == 0 {
		return "", false
	}

	trimmedWorkKey := strings.TrimSpace(workKey)
	var chosen string

	switch mode {
	case domain.SyncExecModeOrdered:
		for _, hid := range order {
			if e.isPeerOnlineLocked(hid) {
				chosen = hid
				break
			}
		}
		if chosen == "" {
			chosen = online[0]
		}

	case domain.SyncExecModeRoundRobin:
		ring := make([]string, 0, len(online))
		seen := make(map[string]bool, len(online))
		for _, hid := range order {
			if !e.isPeerOnlineLocked(hid) {
				continue
			}
			key := strings.ToLower(hid)
			if seen[key] {
				continue
			}
			seen[key] = true
			ring = append(ring, hid)
		}
		for _, hid := range online {
			key := strings.ToLower(hid)
			if seen[key] {
				continue
			}
			seen[key] = true
			ring = append(ring, hid)
		}
		if len(ring) == 0 {
			return "", false
		}
		if trimmedWorkKey == "" {
			chosen = ring[0]
		} else if seq, ok := extractRoundRobinSequence(trimmedWorkKey); ok {
			chosen = ring[int(seq%uint64(len(ring)))]
		} else {
			sum := sha256.Sum256([]byte(trimmedWorkKey))
			idx := int(binary.BigEndian.Uint64(sum[:8]) % uint64(len(ring)))
			chosen = ring[idx]
		}

	case domain.SyncExecModeRandom:
		sum := sha256.Sum256([]byte(spaceID + "|" + trimmedWorkKey))
		idx := int(binary.BigEndian.Uint64(sum[:8]) % uint64(len(online)))
		chosen = online[idx]

	case domain.SyncExecModeLeastBusy:
		orderRank := make(map[string]int, len(order))
		for i, hid := range order {
			orderRank[strings.ToLower(hid)] = i
		}
		unlistedRank := len(order)
		type candidate struct {
			hostID string
			runs   int
			rank   int
			tieSum [32]byte
			lower  string
		}
		cands := make([]candidate, 0, len(online))
		for _, hid := range online {
			lower := strings.ToLower(hid)
			runs := 0
			if strings.EqualFold(hid, selfHostID) {
				runs = selfRuns
			} else {
				runs = e.peerActiveRunsLocked(hid)
			}
			rank, ok := orderRank[lower]
			if !ok {
				rank = unlistedRank
			}
			cands = append(cands, candidate{
				hostID: hid,
				runs:   runs,
				rank:   rank,
				tieSum: sha256.Sum256([]byte(spaceID + "|" + trimmedWorkKey + "|" + lower)),
				lower:  lower,
			})
		}
		sort.Slice(cands, func(i, j int) bool {
			if cands[i].runs != cands[j].runs {
				return cands[i].runs < cands[j].runs
			}
			if cands[i].rank != cands[j].rank {
				return cands[i].rank < cands[j].rank
			}
			if cmp := bytes.Compare(cands[i].tieSum[:], cands[j].tieSum[:]); cmp != 0 {
				return cmp < 0
			}
			return cands[i].lower < cands[j].lower
		})
		chosen = cands[0].hostID

	default:
		return "", false
	}

	if chosen == "" {
		return "", false
	}
	return chosen, selfHostID != "" && !strings.EqualFold(chosen, selfHostID)
}

// ShouldDeferAutoExecution reports whether this host should defer background/automatic
// execution of workKey to another online desktop host under the active execution policy.
func (e *Engine) ShouldDeferAutoExecution(ctx context.Context, workKey string) (targetHostID string, shouldDefer bool) {
	if e == nil {
		return "", false
	}
	target, deferExec := e.SelectExecHostForWork(ctx, workKey)
	if deferExec && target != "" {
		return target, true
	}
	return "", false
}

// PreferredExecHost returns the canonical host ID of the primary preferred execution desktop
// host when operating in ordered mode, and whether it is currently online.
func (e *Engine) PreferredExecHost(ctx context.Context) (hostID string, online bool) {
	if e == nil || e.store == nil {
		return "", false
	}
	mode, order := e.EffectiveExecPolicy(ctx)
	if mode != domain.SyncExecModeOrdered || len(order) == 0 {
		return "", false
	}
	primary := order[0]
	e.mu.RLock()
	defer e.mu.RUnlock()
	if !e.enabled {
		return "", false
	}
	return primary, e.isPeerOnlineLocked(primary)
}

// ShouldDeferToPreferredHost reports whether this host should defer background/automatic
// execution under the active execution policy (legacy entry point delegating to ShouldDeferAutoExecution).
func (e *Engine) ShouldDeferToPreferredHost(ctx context.Context) (preferredHostID string, shouldDefer bool) {
	return e.ShouldDeferAutoExecution(ctx, "")
}

// SetExecPolicy validates and persists the space-wide multi-mode execution policy via LWW CRDT sync,
// releases currently held local worker:* leases that are now deferred to another online desktop host,
// wakes async sync, and returns the updated SyncStatus.
func (e *Engine) SetExecPolicy(ctx context.Context, mode string, hostOrder []string) (*domain.SyncStatus, error) {
	if e == nil || e.store == nil {
		return nil, errors.New("sync engine not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	canonMode, valid := domain.ParseSyncExecMode(mode)
	if !valid {
		return nil, fmt.Errorf("不支持的执行策略模式 %q（仅支持 auto / ordered / round_robin / random / least_busy）", mode)
	}

	canonOrder := make([]string, 0, len(hostOrder))
	seen := make(map[string]bool, len(hostOrder))
	e.mu.RLock()
	for _, raw := range hostOrder {
		target := strings.TrimSpace(raw)
		if target == "" {
			continue
		}
		var matchedCanon string
		found := false
		if e.group != nil {
			for _, m := range e.group.Members {
				if strings.EqualFold(strings.TrimSpace(m.HostID), target) {
					if m.Role == domain.SyncRoleMobileClient {
						e.mu.RUnlock()
						return nil, errors.New("移动端不能设为优先执行主机，请选择桌面端主机")
					}
					matchedCanon = strings.TrimSpace(m.HostID)
					found = true
					break
				}
			}
		}
		if !found && e.hostID != "" && strings.EqualFold(strings.TrimSpace(e.hostID), target) {
			matchedCanon = strings.TrimSpace(e.hostID)
			found = true
		}
		if !found {
			e.mu.RUnlock()
			return nil, fmt.Errorf("sync member %q not found in space", target)
		}
		key := strings.ToLower(matchedCanon)
		if !seen[key] {
			seen[key] = true
			canonOrder = append(canonOrder, matchedCanon)
		}
	}
	e.mu.RUnlock()

	if _, _, err := e.store.SetSyncExecPolicy(ctx, canonMode, canonOrder); err != nil {
		return nil, err
	}

	e.mu.Lock()
	clear(e.remoteLeaseHolders)
	e.mu.Unlock()
	e.releaseDeferredWorkerLeasesAsync(ctx)

	e.NotifyLocalWrite()
	if e.IsEnabled() {
		select {
		case e.wakeSyncCh <- struct{}{}:
		default:
		}
	}
	e.emitStatus(ctx)
	return e.Status(ctx), nil
}

// releaseDeferredWorkerLeasesAsync releases any currently held local worker:* leases that are
// now deferred to another online desktop host under the active execution policy, using a bounded
// 5s async context without touching in-flight task:* or cr:* leases.
func (e *Engine) releaseDeferredWorkerLeasesAsync(ctx context.Context) {
	if e == nil || e.closed.Load() {
		return
	}
	e.mu.RLock()
	var workerNames []string
	for logicalName, h := range e.heldLeases {
		if strings.HasPrefix(logicalName, "worker:") && h != nil {
			workerNames = append(workerNames, logicalName)
		}
	}
	e.mu.RUnlock()
	if len(workerNames) == 0 {
		return
	}

	var deferredWorkers []string
	for _, logicalName := range workerNames {
		if _, deferExec := e.ShouldDeferAutoExecution(ctx, logicalName); deferExec {
			deferredWorkers = append(deferredWorkers, logicalName)
		}
	}
	if len(deferredWorkers) == 0 {
		return
	}

	var toRelease []*LeaseHandle
	e.mu.Lock()
	lm := e.leases
	for _, logicalName := range deferredWorkers {
		if h := e.heldLeases[logicalName]; h != nil {
			toRelease = append(toRelease, h)
			delete(e.heldLeases, logicalName)
		}
	}
	e.mu.Unlock()
	if lm != nil && len(toRelease) > 0 {
		go func(handles []*LeaseHandle) {
			if e.closed.Load() {
				return
			}
			relCtx, cancel := context.WithTimeout(e.lifecycleCtx(), 5*time.Second)
			defer cancel()
			for _, h := range handles {
				_ = lm.Release(relCtx, h)
			}
		}(toRelease)
	}
}

// SetPreferredExecHost sets or clears the space-wide preferred execution host by delegating to SetExecPolicy
// (non-empty target -> ordered mode with target at front preserving remaining order; empty -> auto mode).
func (e *Engine) SetPreferredExecHost(ctx context.Context, targetHostID string) (*domain.SyncStatus, error) {
	if e == nil || e.store == nil {
		return nil, errors.New("sync engine not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	target := strings.TrimSpace(targetHostID)
	_, curOrder := e.EffectiveExecPolicy(ctx)
	if target == "" {
		return e.SetExecPolicy(ctx, domain.SyncExecModeAuto, curOrder)
	}
	nextOrder := make([]string, 0, len(curOrder)+1)
	nextOrder = append(nextOrder, target)
	for _, existing := range curOrder {
		if !strings.EqualFold(existing, target) {
			nextOrder = append(nextOrder, existing)
		}
	}
	return e.SetExecPolicy(ctx, domain.SyncExecModeOrdered, nextOrder)
}
