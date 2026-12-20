package sync

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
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
	chunkRetentionAge       = 30 * 24 * time.Hour
	orphanBlobGCInterval    = 7 * 24 * time.Hour
	uploadDebounceWindow    = 1200 * time.Millisecond
	activePollInterval      = 10 * time.Second
	wsConnectedPollInterval = 60 * time.Second
	webdavActivePoll        = 20 * time.Second
	idlePollInterval        = 45 * time.Second
	lockedPollInterval      = 120 * time.Second
	hotSyncPollInterval     = 60 * time.Second
	profilePublishMinGap    = 90 * time.Second
	peerOnlineWindow        = 4 * time.Minute
	groupRefreshMinGap      = 60 * time.Second
	migrationCheckMinGap    = 10 * time.Minute
	maxOpsPerSnapshotPart        = 1500
	sameKeyEpochLookback         = 32
	maxAttachmentBlobUploadBytes = 20 * 1024 * 1024
)

// EngineOptions injects desktop dependencies into the distributed Sync Engine.
type EngineOptions struct {
	Store                  *store.Store
	EmitFn                 func(event string, payload any)
	OnMembersChanged       func(ctx context.Context, group domain.SyncSpaceGroup)
	OnHotOpsPush           func(ctx context.Context, ops []domain.SyncOp)
	OnDualRunConflict      func(ctx context.Context, res DualRunResolution)
	OnRemoteChanges        func(ctx context.Context, summary store.RemoteSyncChangeSummary)
	OnRemoteUpdateCommand  func(ctx context.Context, cmd domain.RemoteUpdateCommand)
	LocalRoutesProvider    func() []string
	ConnectEnabledProvider func() bool
	MailboxFactory         func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error)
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
	localRoutesProvider    func() []string
	connectEnabledProvider func() bool
	mailboxFactory         func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error)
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
	peers              map[string]domain.SyncPeerProfile
	peerProfileETags   map[string]string
	heldLeases         map[string]*LeaseHandle
	remoteLeaseHolders map[string]cachedRemoteLease
	uploadedBlobs      map[string]bool
	blobUploadInFlight atomic.Bool

	lastSyncAt           *time.Time
	lastCompactionAt     time.Time
	lastGCAt             time.Time
	lastProfileAt        time.Time
	lastProfileSig       string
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

	syncOpMu         sync.Mutex // structural space mutations (Init / Approve / Revoke / Migrate)
	syncRunMu        sync.Mutex // full SyncOnce cycle
	uploadMu         sync.Mutex // independent fast upload path (FlushPendingOps)
	profilePublishMu sync.Mutex // serialize profile.enc uploads so async update progress stays ordered
	remoteUpdateMu   sync.Mutex // deduplicate concurrent remote update command receipt
	wakeUploadCh  chan struct{}
	wakeSyncCh    chan struct{}
	restartWakeCh chan struct{}
	wsCancel      context.CancelFunc
	closed        atomic.Bool
}

var _ domain.SyncCoordinator = (*Engine)(nil)

// NewEngine creates a distributed sync Engine bound to store.
func NewEngine(opts EngineOptions) *Engine {
	nowFn := opts.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	e := &Engine{
		store:             opts.Store,
		emitFn:            opts.EmitFn,
		onMembersChanged:  opts.OnMembersChanged,
		onHotOpsPush:           opts.OnHotOpsPush,
		onDualRunConflict:      opts.OnDualRunConflict,
		onRemoteChanges:        opts.OnRemoteChanges,
		onRemoteUpdateCommand:  opts.OnRemoteUpdateCommand,
		localRoutesProvider:    opts.LocalRoutesProvider,
		connectEnabledProvider: opts.ConnectEnabledProvider,
		mailboxFactory:         opts.MailboxFactory,
		nowFn:                  nowFn,
		state:                  "disabled",
		activityMode:           "active",
		peers:                  make(map[string]domain.SyncPeerProfile),
		peerProfileETags:       make(map[string]string),
		heldLeases:             make(map[string]*LeaseHandle),
		remoteLeaseHolders:     make(map[string]cachedRemoteLease),
		uploadedBlobs:          make(map[string]bool),
		wakeUploadCh:       make(chan struct{}, 1),
		wakeSyncCh:        make(chan struct{}, 1),
		restartWakeCh:     make(chan struct{}, 1),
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
	defer e.mu.RUnlock()
	return e.hostName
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

// Init loads persisted sync space metadata, checks for portable-directory machine clones,
// and activates the store OpLog recorder if sync is enabled.
func (e *Engine) Init(ctx context.Context) error {
	e.syncOpMu.Lock()
	defer e.syncOpMu.Unlock()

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
	e.enabled = sc.Enabled && meta != nil && meta.SpaceID != ""
	if !e.enabled {
		e.state = "disabled"
		e.group = nil
		e.mu.Unlock()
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
	}
	e.leases = NewLeaseManager(mb, meta.SpaceID, meta.GroupEpoch, e.hostID, e.hostName, sub, e.clock)
	e.state = "idle"
	hostID := e.hostID
	clk := e.clock
	e.mu.Unlock()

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
	if e.meta != nil && e.meta.SyncCredentials != sc.SyncCredentials {
		e.meta.SyncCredentials = sc.SyncCredentials
		e.meta.UpdatedAt = e.nowFn().UTC()
		_ = e.store.SaveSyncSpaceMeta(ctx, *e.meta)
	}
	e.mu.Unlock()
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
		if err := e.Init(ctx); err != nil {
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
		e.mu.Lock()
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
		e.enabled = false
		e.state = "disabled"
		e.mu.Unlock()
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

	meta := domain.SyncSpaceMeta{
		SpaceID:         root.SpaceID,
		SpacePubKey:     group.SpacePubKey,
		RecoveryXPub:    group.RecoveryXPub,
		GroupEpoch:      1,
		MailboxKind:     sc.MailboxKind,
		SyncCredentials: sc.SyncCredentials,
		MachineGUIDHash: MachineGUIDHash(),
		HostID:          hostID,
		HostName:        hostName,
		EpochKeyB64:     connectproto.EncodeB64(epochKey),
		LastGroup:       cloneGroupPtr(&group),
		UpdatedAt:       e.nowFn().UTC(),
	}
	if err := e.store.SaveSyncSpaceMeta(ctx, meta); err != nil {
		return "", nil, err
	}

	e.mu.Lock()
	e.cfg = sc
	e.meta = &meta
	e.group = &group
	e.groupETag = groupETag
	e.epochKey = epochKey
	e.subkeys = sub
	e.mb = mb
	e.leases = NewLeaseManager(mb, root.SpaceID, 1, hostID, hostName, sub, e.clock)
	e.enabled = true
	e.state = "idle"
	e.lastError = ""
	e.mu.Unlock()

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
			if xPub, dErr := connectproto.DecodeB64(m.X25519PubKey); dErr == nil {
				if w, wErr := WrapEpochKey(epochKey, xPub, spaceID, next.Epoch); wErr == nil {
					next.WrappedEpochKeys[m.HostID] = w
				}
			}
		}
	}
	if recPub, dErr := connectproto.DecodeB64(next.RecoveryXPub); dErr == nil {
		if w, wErr := WrapEpochKey(epochKey, recPub, spaceID, next.Epoch); wErr == nil {
			next.WrappedEpochKeys["recovery"] = w
		}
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
	e.mu.Lock()
	e.group = &next
	e.groupETag = newETag
	e.subkeys = sub
	if e.meta != nil {
		e.meta.GroupEpoch = next.Epoch
		e.meta.LastGroup = cloneGroupPtr(&next)
		e.meta.UpdatedAt = e.nowFn().UTC()
		_ = e.store.SaveSyncSpaceMeta(ctx, *e.meta)
	}
	e.leases = NewLeaseManager(mb, spaceID, next.Epoch, e.hostID, e.hostName, sub, e.clock)
	e.mu.Unlock()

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

	meta := domain.SyncSpaceMeta{
		SpaceID:         p.SpaceID,
		SpacePubKey:     p.SpacePubKey,
		RecoveryXPub:    p.RecoveryXPub,
		GroupEpoch:      epoch,
		MailboxKind:     sc.MailboxKind,
		SyncCredentials: sc.SyncCredentials,
		MachineGUIDHash: MachineGUIDHash(),
		HostID:          hostID,
		HostName:        hostName,
		EpochKeyB64:     connectproto.EncodeB64(ek),
		LastGroup:       cloneGroupPtr(grp),
		UpdatedAt:       e.nowFn().UTC(),
	}
	if err := e.store.SaveSyncSpaceMeta(ctx, meta); err != nil {
		return nil, err
	}

	e.mu.Lock()
	e.cfg = sc
	e.meta = &meta
	e.group = grp
	e.groupETag = grpETag
	e.epochKey = ek
	e.subkeys = sub
	e.mb = mb
	e.leases = NewLeaseManager(mb, p.SpaceID, epoch, hostID, hostName, sub, e.clock)
	e.enabled = true
	e.state = "idle"
	e.lastError = ""
	e.mu.Unlock()

	e.store.SetSyncCredentialsEnabled(sc.SyncCredentials)
	e.store.SetSyncRecorder(hostID, e.clock.Next)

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
	sub, err := DeriveEpochSubkeys(epochKey, root.SpaceID, nextGroup.Epoch)
	if err != nil {
		return nil, err
	}
	meta := domain.SyncSpaceMeta{
		SpaceID:         root.SpaceID,
		SpacePubKey:     nextGroup.SpacePubKey,
		RecoveryXPub:    nextGroup.RecoveryXPub,
		GroupEpoch:      nextGroup.Epoch,
		MailboxKind:     sc.MailboxKind,
		SyncCredentials: sc.SyncCredentials,
		MachineGUIDHash: MachineGUIDHash(),
		HostID:          hostID,
		HostName:        hostName,
		EpochKeyB64:     connectproto.EncodeB64(epochKey),
		LastGroup:       cloneGroupPtr(&nextGroup),
		UpdatedAt:       e.nowFn().UTC(),
	}
	if err := e.store.SaveSyncSpaceMeta(ctx, meta); err != nil {
		return nil, err
	}

	e.mu.Lock()
	e.cfg = sc
	e.meta = &meta
	e.group = &nextGroup
	e.groupETag = newETag
	e.epochKey = epochKey
	e.subkeys = sub
	e.mb = mb
	e.leases = NewLeaseManager(mb, root.SpaceID, nextGroup.Epoch, hostID, hostName, sub, e.clock)
	e.enabled = true
	e.state = "idle"
	e.lastError = ""
	e.mu.Unlock()

	e.store.SetSyncCredentialsEnabled(sc.SyncCredentials)
	e.store.SetSyncRecorder(hostID, e.clock.Next)

	// Decrypt & apply history from curGroup.Epoch (previous epoch objects) and current epoch.
	if prevOps, pErr := e.collectAllRemoteOps(ctx, mb, root.SpaceID, curGroup.Epoch, epochKey); pErr == nil && len(prevOps) > 0 {
		validPrev := make([]domain.SyncOp, 0, len(prevOps))
		for _, op := range prevOps {
			if drift, hErr := e.clock.Receive(op.HLC); hErr != nil || drift {
				continue
			}
			validPrev = append(validPrev, op)
		}
		_, _ = e.store.ApplyRemoteSyncOpsBatch(ctx, validPrev)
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

	// List all old objects BEFORE rotating so we can physically purge old-epoch chunks/snapshots afterward.
	oldObjs, _ := mb.List(ctx, "hosts/")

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
	e.leases = NewLeaseManager(mb, spaceID, newEpoch, e.hostID, e.hostName, newSub, e.clock)
	e.mu.Unlock()
	_ = e.store.SaveSyncSpaceMeta(ctx, metaCopy)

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

	e.emitMembersChanged(ctx)
	e.emitStatus(ctx)
	return e.Status(ctx), nil
}

// MigrateMailbox smoothly migrates an existing Sync Space from one mailbox backend to another (e.g. WebDAV <-> Relay)
// while writing a signed mailbox_migrated pointer to the old mailbox (§7.1).
func (e *Engine) MigrateMailbox(ctx context.Context, req CreateSpaceRequest) (*domain.SyncStatus, error) {
	e.syncOpMu.Lock()
	defer e.syncOpMu.Unlock()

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
	if rm, ok := newMB.(*mailbox.RelayMailbox); ok {
		if _, _, err := rm.InitSpace(ctx, group, req.InviteToken); err != nil {
			// If space already initialized on target relay, proceed with PutIfMatch.
			gRaw, _ := json.Marshal(group)
			if _, pErr := newMB.Put(ctx, "group.json", gRaw); pErr != nil {
				return nil, err
			}
		}
	} else {
		gRaw, _ := json.Marshal(group)
		if _, err := newMB.Put(ctx, "group.json", gRaw); err != nil {
			return nil, err
		}
	}

	// Switch engine to new mailbox and upload full merged snapshot.
	e.mu.Lock()
	e.mb = newMB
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
	e.leases = NewLeaseManager(newMB, meta.SpaceID, meta.GroupEpoch, e.hostID, e.hostName, e.subkeys, e.clock)
	e.mu.Unlock()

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
	meta.UpdatedAt = e.nowFn().UTC()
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

// RunLoop executes the background debounced uploader, adaptive poller, Relay WS wake listener,
// periodic compaction, and 7-day orphan blob GC until ctx is canceled.
func (e *Engine) RunLoop(ctx context.Context) {
	if e.SelfHostID() == "" {
		_ = e.Init(ctx)
	}
	var debounceTimer *time.Timer
	var debounceC <-chan time.Time
	var wakeSyncTimer *time.Timer
	var wakeSyncC <-chan time.Time

	startWSIfRelay := func() {
		e.mu.Lock()
		if e.wsCancel != nil {
			e.wsCancel()
			e.wsCancel = nil
		}
		rm, ok := e.mb.(*mailbox.RelayMailbox)
		enabled := e.enabled
		if !ok || !enabled {
			e.mu.Unlock()
			return
		}
		wsCtx, cancel := context.WithCancel(ctx)
		e.wsCancel = cancel
		e.mu.Unlock()
		go func() {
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
					e.wsConnected = up
					if up {
						e.groupCheckNeeded = true
					}
					e.mu.Unlock()
				}, func(ev mailbox.WakeEvent) {
					if ev.Key == "group.json" {
						e.mu.Lock()
						e.groupCheckNeeded = true
						e.mu.Unlock()
					}
					if ev.HostID != e.SelfHostID() && isWakeRelevantKey(ev.Key) {
						select {
						case e.wakeSyncCh <- struct{}{}:
						default:
						}
					}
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
		go func() { _ = e.SyncOnce(ctx) }()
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
			if e.IsEnabled() {
				_ = e.FlushPendingOps(ctx)
			}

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
			if e.IsEnabled() {
				_ = e.SyncOnce(ctx)
			}

		case <-e.restartWakeCh:
			startWSIfRelay()

		case <-pollTimer.C:
			if e.IsEnabled() {
				e.mu.RLock()
				curState := e.state
				e.mu.RUnlock()
				// Respect frozen / clone_conflict / upgrade_required / quota_exceeded / revoked error halt (§4.5, §7.1).
				if curState != "frozen" && curState != "clone_conflict" && curState != "upgrade_required" && curState != "error" && curState != "quota_exceeded" {
					_ = e.SyncOnce(ctx)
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
		if !e.enabled || e.mb == nil || e.meta == nil || e.subkeys == nil || e.state == "frozen" || e.state == "clone_conflict" || e.state == "upgrade_required" || e.state == "error" {
			e.mu.RUnlock()
			return nil
		}
		mb := e.mb
		meta := *e.meta
		sub := e.subkeys
		hostID := e.hostID
		hotPush := e.onHotOpsPush
		lanHot := e.cfg.EnableLANHotSync
		e.mu.RUnlock()

		pending, err := e.store.ListPendingSyncOps(ctx, 200)
		if err != nil || len(pending) == 0 {
			return err
		}

		// Fast-path LAN direct hot-op push to connected same-space desktop peers.
		if lanHot && hotPush != nil {
			go hotPush(context.Background(), pending)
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
		ct, err := e.encryptChunk(sub.OpsKey, meta.SpaceID, meta.GroupEpoch, hostID, objKey, env)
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
				_ = e.CompactNow(ctx, true)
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
		e.mu.Lock()
		e.opsSinceCompact += len(pending)
		e.mu.Unlock()

		if len(pending) < 200 {
			return nil
		}
	}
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
	mb := e.mb
	lastMigCheck := e.lastMigrationCheckAt
	e.mu.RUnlock()

	e.mu.Lock()
	e.state = "syncing"
	e.evictExpiredLeasesLocked()
	e.mu.Unlock()

	// 0. Lazily probe WebDAV CAS support once per session so non-CAS servers fall back safely (§7.1).
	if wd, ok := mb.(*mailbox.WebDAVMailbox); ok {
		wd.ProbeCAS(ctx)
	}

	// 1. Refresh group.json and handle key rotations if another desktop_admin rotated epoch.
	// Skip redundant HTTP round-trip when Relay WS is connected, group is cached, and <60s elapsed without group.json wake.
	e.mu.RLock()
	skipGroup := e.wsConnected && e.group != nil && e.groupETag != "" && !e.groupCheckNeeded && !e.lastGroupCheckAt.IsZero() && e.nowFn().Sub(e.lastGroupCheckAt) < groupRefreshMinGap
	e.mu.RUnlock()
	if !skipGroup {
		if err := e.refreshGroup(ctx); err != nil {
			e.handleMailboxError(ctx, err)
			return err
		}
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

	// 6. Periodic compaction & 7-day orphan blob GC.
	e.mu.RLock()
	needCompact := e.opsSinceCompact >= compactionOpThreshold || (!e.lastCompactionAt.IsZero() && e.nowFn().Sub(e.lastCompactionAt) >= compactionMaxAge)
	needGC := e.lastGCAt.IsZero() || e.nowFn().Sub(e.lastGCAt) >= orphanBlobGCInterval
	e.mu.RUnlock()
	if needCompact {
		_ = e.CompactNow(ctx, true)
	}
	if needGC {
		_ = e.RunOrphanBlobGC(ctx)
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

	if rm, ok := mb.(*mailbox.RelayMailbox); ok && cur != nil && curETag != "" {
		raw, etag, err := rm.GetIfModified(ctx, "group.json", curETag)
		if errors.Is(err, mailbox.ErrNotModified) {
			e.mu.Lock()
			e.lastGroupCheckAt = e.nowFn()
			e.groupCheckNeeded = false
			e.mu.Unlock()
			return nil
		}
		if err != nil {
			return err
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
	if err := validateFetchedGroupAgainstLocal(meta, cur, *grp); err != nil {
		return err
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

	// Unwrap new epoch key if available for this host, and persist verified LastGroup for restart trust continuity.
	e.mu.Lock()
	metaDirty := e.meta.LastGroup == nil || grp.Epoch > e.meta.GroupEpoch
	if w, ok := grp.WrappedEpochKeys[hostID]; ok && hostXPriv != nil {
		if newEK, uErr := UnwrapEpochKey(w, hostXPriv, meta.SpaceID, grp.Epoch); uErr == nil && len(newEK) == 32 {
			if newSub, sErr := DeriveEpochSubkeys(newEK, meta.SpaceID, grp.Epoch); sErr == nil {
				e.epochKey = newEK
				e.subkeys = newSub
				e.meta.GroupEpoch = grp.Epoch
				e.meta.EpochKeyB64 = connectproto.EncodeB64(newEK)
				e.leases = NewLeaseManager(mb, meta.SpaceID, grp.Epoch, e.hostID, e.hostName, newSub, e.clock)
				metaDirty = true
			}
		}
	}
	e.group = grp
	e.groupETag = etag
	if metaDirty && e.meta != nil {
		e.meta.GroupEpoch = grp.Epoch
		e.meta.LastGroup = cloneGroupPtr(grp)
		e.meta.UpdatedAt = e.nowFn().UTC()
		_ = e.store.SaveSyncSpaceMeta(ctx, *e.meta)
	}
	e.mu.Unlock()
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

func snapshotGenerationKey(objKey string) string {
	base := strings.TrimSuffix(objKey, ".enc")
	if idx := strings.LastIndex(base, "_p"); idx > 0 {
		suffix := base[idx+2:]
		allDigits := len(suffix) > 0
		for i := 0; i < len(suffix); i++ {
			if suffix[i] < '0' || suffix[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return base[:idx]
		}
	}
	return base
}

func (e *Engine) pullRemoteHosts(ctx context.Context) (store.RemoteSyncChangeSummary, error) {
	var totalSummary store.RemoteSyncChangeSummary
	e.mu.RLock()
	mb := e.mb
	meta := *e.meta
	sub := e.subkeys
	selfHostID := e.hostID
	e.mu.RUnlock()

	objs, err := mb.List(ctx, "hosts/")
	if err != nil {
		return totalSummary, err
	}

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

	for hid, hf := range byHost {
		if hf.profile != "" {
			e.mu.RLock()
			prevStamp := e.peerProfileETags[hid]
			existingPeer, hasPeer := e.peers[hid]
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
				// Refresh online freshness without redundant network GET.
				existingPeer.Online = e.nowFn().Sub(existingPeer.LastHeartbeat) <= peerOnlineWindow
				e.mu.Lock()
				e.peers[hid] = existingPeer
				e.mu.Unlock()
			}
		}

		cursor, _ := e.store.GetSyncCursor(ctx, hid)
		if cursor == nil {
			cursor = &domain.SyncCursor{HostID: hid}
		}

		// Apply ALL parts of the latest snapshot generation if newer than cursor.LastSnapshot.
		sort.Strings(hf.snapshots)
		if len(hf.snapshots) > 0 {
			latestSnap := hf.snapshots[len(hf.snapshots)-1]
			latestGen := snapshotGenerationKey(latestSnap)
			if latestSnap > cursor.LastSnapshot {
				snapOK := true
				for _, sk := range hf.snapshots {
					if snapshotGenerationKey(sk) != latestGen {
						continue
					}
					chunkSummary, sErr := e.downloadAndApplyChunk(ctx, mb, meta.SpaceID, meta.GroupEpoch, hid, sk, sub.OpsKey)
					totalSummary.Merge(chunkSummary)
					if sErr != nil {
						if strings.Contains(sErr.Error(), "upgrade_required") {
							return totalSummary, sErr
						}
						snapOK = false
						break
					}
				}
				if snapOK {
					cursor.LastSnapshot = latestSnap
				}
			}
		}

		// Apply incremental op chunks strictly after cursor.LastChunk.
		sort.Strings(hf.ops)
		for _, opKey := range hf.ops {
			if opKey <= cursor.LastChunk {
				continue
			}
			chunkSummary, err := e.downloadAndApplyChunk(ctx, mb, meta.SpaceID, meta.GroupEpoch, hid, opKey, sub.OpsKey)
			totalSummary.Merge(chunkSummary)
			if err != nil {
				if strings.Contains(err.Error(), "upgrade_required") {
					return totalSummary, err
				}
				if errors.Is(err, mailbox.ErrNotFound) {
					// Chunk was GC'd between List and Get; skip only missing objects.
					continue
				}
				if !errors.Is(err, errTransientMailbox) {
					// Non-transient chunk error (e.g. decrypt failure before epoch rotation): force group refresh on next sync.
					e.mu.Lock()
					e.groupCheckNeeded = true
					e.mu.Unlock()
				}
				// Stop advancing cursor on transient transport, decrypt, or clock-drift failures so this chunk is retried next sync.
				break
			}
			cursor.LastChunk = opKey
		}

		cursor.LastSeenAt = e.nowFn().UTC()
		_ = e.store.SaveSyncCursor(ctx, *cursor)
	}
	return totalSummary, nil
}

func (e *Engine) downloadAndApplyChunk(ctx context.Context, mb mailbox.SyncMailbox, spaceID string, epoch int, hostID, objKey string, opsKey []byte) (store.RemoteSyncChangeSummary, error) {
	var empty store.RemoteSyncChangeSummary
	raw, _, err := mb.Get(ctx, objKey)
	if err != nil {
		if errors.Is(err, mailbox.ErrNotFound) {
			return empty, err
		}
		return empty, fmt.Errorf("%w: %v", errTransientMailbox, err)
	}
	env, err := e.decryptChunkAnySameKeyEpoch(opsKey, spaceID, epoch, hostID, objKey, raw)
	if err != nil {
		return empty, err
	}
	if env.ProtocolMajor > domain.SyncProtocolMajor {
		e.mu.Lock()
		e.state = "upgrade_required"
		e.lastError = fmt.Sprintf("收到主机 %s 的 v%d 同步分片，请升级 StarHelm", hostID, env.ProtocolMajor)
		e.mu.Unlock()
		return empty, errors.New("upgrade_required")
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
		if len(hk.snaps) > 0 {
			latestGen := snapshotGenerationKey(hk.snaps[len(hk.snaps)-1])
			for _, sk := range hk.snaps {
				if snapshotGenerationKey(sk) == latestGen {
					keysToRead = append(keysToRead, sk)
				}
			}
		}
		sort.Strings(hk.ops)
		keysToRead = append(keysToRead, hk.ops...)
		for _, k := range keysToRead {
			raw, _, gErr := mb.Get(ctx, k)
			if gErr != nil {
				continue
			}
			env, dErr := e.decryptChunkWithEpochKey(epochKey, sub.OpsKey, spaceID, epoch, hid, k, raw)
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
	e.mu.RUnlock()
	return e.decryptChunkWithEpochKey(ek, opsKey, spaceID, epoch, hostID, objKey, ct)
}

func (e *Engine) decryptChunkWithEpochKey(epochKey, curOpsKey []byte, spaceID string, epoch int, hostID, objKey string, ct []byte) (*OpChunkEnvelope, error) {
	if env, err := e.decryptChunk(curOpsKey, spaceID, epoch, hostID, objKey, ct); err == nil {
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
		if env, err := e.decryptChunk(sub.OpsKey, spaceID, ep, hostID, objKey, ct); err == nil {
			return env, nil
		}
	}
	return nil, fmt.Errorf("sync: decrypt chunk %s failed at epoch %d", objKey, epoch)
}

func (e *Engine) encryptChunk(opsKey []byte, spaceID string, epoch int, hostID, objKey string, env OpChunkEnvelope) ([]byte, error) {
	raw, err := json.Marshal(env)
	if err != nil {
		return nil, err
	}
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	if _, err := gz.Write(raw); err != nil {
		_ = gz.Close()
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return EncryptObject(opsKey, spaceID, epoch, hostID, objKey, gzBuf.Bytes())
}

func (e *Engine) decryptObjectAnySameKeyEpoch(keyKind string, curKey []byte, spaceID string, epoch int, hostID, objKey string, ct []byte) ([]byte, error) {
	if pt, err := DecryptObject(curKey, spaceID, epoch, hostID, objKey, ct); err == nil {
		return pt, nil
	}
	e.mu.RLock()
	epochKey := e.epochKey
	e.mu.RUnlock()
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
		k := sub.OpsKey
		if keyKind == "blob" {
			k = sub.BlobKey
		}
		if pt, err := DecryptObject(k, spaceID, ep, hostID, objKey, ct); err == nil {
			return pt, nil
		}
	}
	return nil, fmt.Errorf("sync: decrypt %s failed at epoch %d", objKey, epoch)
}

func (e *Engine) decryptChunk(opsKey []byte, spaceID string, epoch int, hostID, objKey string, ct []byte) (*OpChunkEnvelope, error) {
	pt, err := DecryptObject(opsKey, spaceID, epoch, hostID, objKey, ct)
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

func (e *Engine) uploadSnapshot(ctx context.Context, ops []domain.SyncOp, isCompaction bool) error {
	e.mu.RLock()
	mb := e.mb
	meta := *e.meta
	sub := e.subkeys
	hostID := e.hostID
	e.mu.RUnlock()

	hlc := e.clock.Next()
	putPart := func(objKey string, partOps []domain.SyncOp) error {
		env := OpChunkEnvelope{
			ProtocolMajor: domain.SyncProtocolMajor,
			ProtocolMinor: domain.SyncProtocolMinor,
			Kind:          "snapshot",
			SpaceID:       meta.SpaceID,
			Epoch:         meta.GroupEpoch,
			HostID:        hostID,
			CreatedAt:     e.nowFn().UTC(),
			Ops:           partOps,
		}
		ct, err := e.encryptChunk(sub.OpsKey, meta.SpaceID, meta.GroupEpoch, hostID, objKey, env)
		if err != nil {
			return err
		}
		if ext, ok := mb.(mailbox.ExtendedMailbox); ok {
			_, err = ext.PutWithOptions(ctx, objKey, ct, "", false, mailbox.PutOptions{IsCompaction: isCompaction})
		} else {
			_, err = mb.Put(ctx, objKey, ct)
		}
		return err
	}

	if len(ops) <= maxOpsPerSnapshotPart {
		return putPart(fmt.Sprintf("hosts/%s/snapshots/snap_%s.enc", hostID, hlc), ops)
	}
	partIdx := 0
	for start := 0; start < len(ops); start += maxOpsPerSnapshotPart {
		end := start + maxOpsPerSnapshotPart
		if end > len(ops) {
			end = len(ops)
		}
		objKey := fmt.Sprintf("hosts/%s/snapshots/snap_%s_p%03d.enc", hostID, hlc, partIdx)
		if err := putPart(objKey, ops[start:end]); err != nil {
			return err
		}
		partIdx++
	}
	return nil
}

// CompactNow generates a fresh encrypted snapshot of local state and prunes covered chunks older than 30 days (§5.5).
func (e *Engine) CompactNow(ctx context.Context, pruneOld bool) error {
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
	cutoff := now.Add(-chunkRetentionAge)
	if pruneOld {
		if objs, lErr := mb.List(ctx, fmt.Sprintf("hosts/%s/", hostID)); lErr == nil {
			var snaps []mailbox.MailboxObject
			for _, o := range objs {
				if strings.Contains(o.Key, "/ops/") && !o.ModTime.IsZero() && o.ModTime.Before(cutoff) {
					_ = mb.Delete(ctx, o.Key, "")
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
			for i := 0; i < len(genKeys)-2; i++ {
				parts := byGen[genKeys[i]]
				allOld := len(parts) > 0
				for _, p := range parts {
					if p.ModTime.IsZero() || !p.ModTime.Before(cutoff) {
						allOld = false
						break
					}
				}
				if allOld {
					for _, p := range parts {
						_ = mb.Delete(ctx, p.Key, "")
					}
				}
			}
		}
		_, _ = e.store.PruneUploadedSyncOpsBefore(ctx, cutoff)
	}

	e.mu.Lock()
	e.opsSinceCompact = 0
	e.lastCompactionAt = now
	if e.meta != nil {
		ts := now
		e.meta.LastCompactionAt = &ts
		e.meta.UpdatedAt = now
		_ = e.store.SaveSyncSpaceMeta(ctx, *e.meta)
	}
	e.mu.Unlock()
	return nil
}

// RunOrphanBlobGC runs mark-and-sweep GC under a distributed lease, removing >30d unreferenced blobs (§5.5).
func (e *Engine) RunOrphanBlobGC(ctx context.Context) error {
	tok, ok, err := e.AcquireLease(ctx, "worker:blob_gc", "", 2*time.Minute)
	if err != nil || !ok {
		return err
	}
	defer func() { _ = e.ReleaseLease(ctx, tok) }()

	e.mu.RLock()
	mb := e.mb
	e.mu.RUnlock()
	if mb == nil {
		return nil
	}

	blobs, err := mb.List(ctx, "blobs/")
	if err != nil {
		return err
	}
	// Collect referenced blob hashes from store (task_runs, attachments, blob_ref ops) and active task_runs.
	referenced := map[string]bool{}
	if storeRefs, sErr := e.store.ListReferencedBlobHashes(ctx); sErr == nil {
		for h := range storeRefs {
			referenced[h] = true
		}
	}
	if runs, rErr := e.store.ListActiveTaskRuns(ctx, 30*24*time.Hour); rErr == nil {
		for _, r := range runs {
			if r.DeltaBlobSHA256 != "" {
				referenced[r.DeltaBlobSHA256] = true
			}
		}
	}
	// Also scan latest snapshots from all hosts for blob references so remote-only references are preserved.
	e.mu.RLock()
	metaCopy := e.meta
	subCopy := e.subkeys
	e.mu.RUnlock()
	if metaCopy != nil && subCopy != nil {
		if hostObjs, hErr := mb.List(ctx, "hosts/"); hErr == nil {
			snapsByHost := map[string][]string{}
			for _, o := range hostObjs {
				parts := strings.Split(o.Key, "/")
				if len(parts) >= 4 && parts[0] == "hosts" && parts[2] == "snapshots" {
					snapsByHost[parts[1]] = append(snapsByHost[parts[1]], o.Key)
				}
			}
			for hid, sKeys := range snapsByHost {
				sort.Strings(sKeys)
				if len(sKeys) == 0 {
					continue
				}
				latestGen := snapshotGenerationKey(sKeys[len(sKeys)-1])
				for _, snapKey := range sKeys {
					if snapshotGenerationKey(snapKey) != latestGen {
						continue
					}
					if raw, _, gErr := mb.Get(ctx, snapKey); gErr == nil {
						if env, dErr := e.decryptChunkAnySameKeyEpoch(subCopy.OpsKey, metaCopy.SpaceID, metaCopy.GroupEpoch, hid, snapKey, raw); dErr == nil {
							for _, op := range env.Ops {
								if op.ValueJSON == "" {
									continue
								}
								var ref struct {
									DeltaBlobSHA256 string `json:"deltaBlobSha256"`
									BlobSHA256      string `json:"blobSha256"`
									BlobHash        string `json:"blobHash"`
									Attachments     []struct {
										BlobSHA256 string `json:"blobSha256"`
									} `json:"attachments"`
								}
								if json.Unmarshal([]byte(op.ValueJSON), &ref) == nil {
									if ref.DeltaBlobSHA256 != "" {
										referenced[ref.DeltaBlobSHA256] = true
									}
									if ref.BlobSHA256 != "" {
										referenced[ref.BlobSHA256] = true
									}
									if ref.BlobHash != "" {
										referenced[ref.BlobHash] = true
									}
									for _, att := range ref.Attachments {
										if h := strings.ToLower(strings.TrimSpace(att.BlobSHA256)); h != "" {
											referenced[h] = true
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
	cutoff := e.nowFn().UTC().Add(-chunkRetentionAge)
	for _, b := range blobs {
		if b.ModTime.IsZero() || !b.ModTime.Before(cutoff) {
			continue
		}
		name := strings.TrimSuffix(filepath.Base(b.Key), ".enc")
		if !referenced[name] {
			_ = mb.Delete(ctx, b.Key, "")
		}
	}
	nowGC := e.nowFn().UTC()
	e.mu.Lock()
	e.lastGCAt = nowGC
	if e.meta != nil {
		ts := nowGC
		e.meta.LastGCAt = &ts
		e.meta.UpdatedAt = nowGC
		_ = e.store.SaveSyncSpaceMeta(ctx, *e.meta)
	}
	e.mu.Unlock()
	return nil
}

// SetSelfUpdateProgress updates this host's self-update progress state in memory and
// asynchronously publishes an updated hosts/<hostId>/profile.enc snapshot (coalesced during downloads).
func (e *Engine) SetSelfUpdateProgress(state, targetVersion, errMsg string, progress int) {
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
		if stateChanged || normState != "downloading" || e.lastSelfUpdPubAt.IsZero() || progDelta >= 10 || now.Sub(e.lastSelfUpdPubAt) >= 1500*time.Millisecond {
			shouldPublish = true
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
		pubCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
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
	e.mu.Unlock()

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
		go func() {
			if e.closed.Load() {
				return
			}
			flushCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_ = e.FlushPendingOps(flushCtx)
		}()
	}
	return cmd, nil
}

func (e *Engine) publishProfile(ctx context.Context) error {
	return e.publishProfileThrottled(ctx, true)
}

func (e *Engine) publishProfileThrottled(ctx context.Context, force bool) error {
	e.profilePublishMu.Lock()
	defer e.profilePublishMu.Unlock()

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
	lastProfAt := e.lastProfileAt
	lastProfSig := e.lastProfileSig
	updateState := e.selfUpdateState
	updateProgress := e.selfUpdateProgress
	updateTargetVer := e.selfUpdateTargetVer
	updateErr := e.selfUpdateError
	updateUpdatedAt := e.selfUpdateUpdatedAt
	e.mu.RUnlock()

	activeRuns := 0
	if runs, err := e.store.ListActiveTaskRuns(ctx, 90*time.Second); err == nil {
		for _, r := range runs {
			if r.OwnerHostID == hostID {
				activeRuns++
			}
		}
	}
	var mappedRepos []string
	if mps, err := e.store.ListLocalRepoMappings(ctx); err == nil {
		for _, mp := range mps {
			mappedRepos = append(mappedRepos, mp.RepoName)
		}
	}
	var connectRoutes []string
	if routesFn != nil {
		connectRoutes = routesFn()
	}
	var connectEnabledPtr *bool
	connSig := "nil"
	e.mu.RLock()
	connEnabledFn := e.connectEnabledProvider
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
	sig := fmt.Sprintf("%s|%d|%s|%s|%s|%s|%d|%s|%s",
		hostName, activeRuns, connSig,
		strings.Join(mappedRepos, ","), strings.Join(connectRoutes, ","),
		updateState, updateProgress, updateTargetVer, updateErr)
	now := e.nowFn().UTC()
	if !force && sig == lastProfSig && !lastProfAt.IsZero() && now.Sub(lastProfAt) < profilePublishMinGap {
		return nil
	}
	prof := domain.SyncPeerProfile{
		HostID:              hostID,
		HostName:            hostName,
		Role:                domain.SyncRoleDesktopAdmin,
		Online:              true,
		ConnectEnabled:      connectEnabledPtr,
		ActiveRuns:          activeRuns,
		LastHeartbeat:       now,
		MappedRepos:         mappedRepos,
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
	ct, err := EncryptObject(sub.OpsKey, meta.SpaceID, meta.GroupEpoch, hostID, objKey, raw)
	if err != nil {
		return err
	}
	if _, err = mb.Put(ctx, objKey, ct); err != nil {
		return err
	}
	e.mu.Lock()
	e.lastProfileAt = now
	e.lastProfileSig = sig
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
	for _, list := range byTask {
		if len(list) <= 1 {
			continue
		}
		res := ResolveDualRunConflict(list, now, 90*time.Second)
		if !res.HasConflict {
			continue
		}
		hadSelfLoser := false
		for _, loser := range res.Losers {
			if loser.OwnerHostID == e.SelfHostID() {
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
	case errors.Is(err, mailbox.ErrQuotaExceeded):
		e.state = "quota_exceeded"
		e.lastError = "同步空间配额已满，清理旧数据或扩容后可继续同步"
	case errors.Is(err, mailbox.ErrForbidden):
		e.state = "error"
		e.lastError = "设备同步权限已失效或已被移出空间，请重新配对或使用 24 词恢复口令"
	default:
		e.state = "offline"
		e.lastError = err.Error()
	}
	e.mu.Unlock()
	e.emitStatus(ctx)
}

// --- SyncCoordinator interface methods ---

type cachedRemoteLease struct {
	holder     LeasePayload
	recheckAt  time.Time
}

func (e *Engine) AcquireLease(ctx context.Context, logicalName, runID string, ttl time.Duration) (*domain.SyncLeaseToken, bool, error) {
	e.mu.RLock()
	if !e.enabled || e.leases == nil {
		e.mu.RUnlock()
		return nil, true, nil
	}
	lm := e.leases
	cached, hasCached := e.remoteLeaseHolders[logicalName]
	e.mu.RUnlock()

	now := e.nowFn()
	if hasCached && now.Before(cached.recheckAt) && cached.holder.ExpiresAtMs > now.UTC().UnixMilli() {
		return nil, false, &LeaseHeldError{LogicalName: logicalName, Holder: cached.holder}
	}

	h, err := lm.Acquire(ctx, logicalName, runID, ttl)
	if err != nil {
		var held *LeaseHeldError
		if errors.As(err, &held) {
			if strings.HasPrefix(logicalName, "worker:") && held.Holder.ExpiresAtMs > now.UTC().UnixMilli() {
				recheck := time.UnixMilli(held.Holder.ExpiresAtMs)
				capAt := now.Add(45 * time.Second)
				if recheck.After(capAt) {
					recheck = capAt
				}
				e.mu.Lock()
				e.remoteLeaseHolders[logicalName] = cachedRemoteLease{holder: held.Holder, recheckAt: recheck}
				e.mu.Unlock()
			}
			return nil, false, held
		}
		// When offline / unreachable, allow local execution (protected by offline dual-run circuit breaker on reconnect).
		return nil, true, nil
	}
	e.mu.Lock()
	e.heldLeases[logicalName] = h
	delete(e.remoteLeaseHolders, logicalName)
	e.mu.Unlock()
	return &domain.SyncLeaseToken{
		LogicalName: h.LogicalName,
		ObjectKey:   h.ObjectKey,
		ETag:        h.ETag,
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

func (e *Engine) RenewLease(ctx context.Context, tok *domain.SyncLeaseToken, ttl time.Duration) error {
	if tok == nil {
		return nil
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
	delete(e.heldLeases, tok.LogicalName)
	e.mu.Unlock()
	if lm == nil || h == nil {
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
	if run.HLC == "" {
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
	ct, err := EncryptObject(sub.BlobKey, meta.SpaceID, meta.GroupEpoch, "blob", objKey, encoded)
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
	e.mu.RLock()
	if !e.enabled || e.mb == nil || e.meta == nil || e.subkeys == nil {
		e.mu.RUnlock()
		return nil, errors.New("同步未启用")
	}
	mb := e.mb
	meta := *e.meta
	sub := e.subkeys
	e.mu.RUnlock()

	objKey := "blobs/" + strings.TrimSpace(blobSHA256) + ".enc"
	ct, _, err := mb.Get(ctx, objKey)
	if err != nil {
		return nil, err
	}
	gzBytes, err := e.decryptObjectAnySameKeyEpoch("blob", sub.BlobKey, meta.SpaceID, meta.GroupEpoch, "blob", objKey, ct)
	if err != nil {
		return nil, err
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

func encryptRawAESGCM(key, aad, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	out := make([]byte, len(nonce), len(nonce)+len(plaintext)+gcm.Overhead())
	copy(out, nonce)
	return gcm.Seal(out, nonce, plaintext, aad), nil
}

func decryptRawAESGCM(key, aad, ct []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(ct) < gcm.NonceSize()+gcm.Overhead() {
		return nil, errors.New("sync: ciphertext too short")
	}
	nonce := ct[:gcm.NonceSize()]
	body := ct[gcm.NonceSize():]
	return gcm.Open(nil, nonce, body, aad)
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
	e.mu.RUnlock()

	aad := []byte(meta.SpaceID + "|blob|" + sha256Hex)
	ct, err := encryptRawAESGCM(blobKey, aad, plain)
	if err != nil {
		return err
	}
	objKey := "blobs/" + sha256Hex + ".enc"
	if _, err := mb.Put(ctx, objKey, ct); err != nil {
		return err
	}
	e.mu.Lock()
	if e.uploadedBlobs == nil {
		e.uploadedBlobs = make(map[string]bool)
	}
	e.uploadedBlobs[sha256Hex] = true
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
	epochKey := append([]byte(nil), e.epochKey...)
	e.mu.RUnlock()

	objKey := "blobs/" + sha256Hex + ".enc"
	ct, _, err := mb.Get(ctx, objKey)
	if err != nil {
		return nil, err
	}
	aad := []byte(meta.SpaceID + "|blob|" + sha256Hex)
	plain, dErr := decryptRawAESGCM(blobKey, aad, ct)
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
			if pt, okErr := decryptRawAESGCM(epSub.BlobKey, aad, ct); okErr == nil {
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
		safeName := filepath.Base(strings.TrimSpace(att.Name))
		if safeName == "" || safeName == "." || safeName == string(filepath.Separator) {
			safeName = "attachment.bin"
		}
		safeTask := filepath.Base(strings.TrimSpace(att.TaskID))
		if safeTask == "" || safeTask == "." {
			safeTask = "misc"
		}
		destPath = filepath.Join(e.store.RootDir(), "attachments", safeTask, att.ID+"_"+safeName)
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
	maxAgeDays := e.cfg.AttachmentMaxAgeDay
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
	var pending []domain.Attachment
	seenHash := make(map[string]bool, len(atts))
	e.mu.RLock()
	for _, att := range atts {
		h := strings.ToLower(strings.TrimSpace(att.BlobSHA256))
		if !isValidHex64(h) || seenHash[h] || e.uploadedBlobs[h] {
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
	go func(items []domain.Attachment) {
		defer e.blobUploadInFlight.Store(false)
		bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		for _, att := range items {
			if e.closed.Load() {
				return
			}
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
			// Best-effort upload; errors never interrupt OpLog sync.
			_ = e.UploadBlob(bgCtx, h, plain)
		}
	}(pending)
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
		defer func() { _ = e.ReleaseLease(ctx, leaseTok) }()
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
			wtDir := filepath.Join(e.store.RootDir(), "handoff_worktrees", t.ID)
			if err := ApplyWorkspaceDeltaInWorktree(ctx, localRepoPath, wtDir, bundle); err != nil {
				return "", handoffCtx, err
			}
			worktreePath = wtDir
			_ = e.store.SaveTaskLocalRuntime(ctx, domain.TaskLocalRuntime{
				TaskID:        t.ID,
				RepoPath:      localRepoPath,
				WorkspacePath: wtDir,
				UpdatedAt:     e.nowFn().UTC(),
			})
		}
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
		}
		return true, nil
	}); uErr != nil {
		return worktreePath, handoffCtx, fmt.Errorf("更新任务归属主机失败: %w", uErr)
	}
	e.NotifyLocalWrite()
	return worktreePath, handoffCtx, nil
}

// ScanLocalRepoMappings scans configured repos in AppSettings and records canonical Git remote mappings.
func (e *Engine) ScanLocalRepoMappings(ctx context.Context) (int, error) {
	cfg, err := e.store.LoadSettings(ctx)
	if err != nil {
		return 0, err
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
		if existing, _ := e.store.ListLocalRepoMappings(ctx); len(existing) > 0 {
			for _, ex := range existing {
				if ex.RepoCanonicalID == cid && ex.WIPBranchMode != "" {
					wipMode = ex.WIPBranchMode
				}
			}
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
	selfID := e.SelfHostID()
	validOps := make([]domain.SyncOp, 0, len(ops))
	for _, op := range ops {
		if op.HostID == selfID {
			continue
		}
		if drift, hErr := e.clock.Receive(op.HLC); hErr != nil || drift {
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
	if e.emitFn != nil {
		e.emitFn("state:changed", nil)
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

	if pending, err := e.store.CountPendingSyncOps(ctx); err == nil {
		st.PendingOps = pending
	}
	if mappings, err := e.store.ListLocalRepoMappings(ctx); err == nil {
		st.RepoMappings = mappings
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
