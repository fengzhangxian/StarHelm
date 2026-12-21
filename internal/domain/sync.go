package domain

import (
	"context"
	"time"
)

const (
	// SyncProtocolVersion identifies the distributed sync wire & op schema version.
	SyncProtocolMajor = 1
	SyncProtocolMinor = 0

	// SyncMailboxKind values.
	SyncMailboxRelay  = "relay"
	SyncMailboxWebDAV = "webdav"
	SyncMailboxS3     = "s3"

	// SyncMemberRole values.
	SyncRoleDesktopAdmin = "desktop_admin"
	SyncRoleMobileClient = "mobile_client"

	// WIPBranchMode values for per-repo handoff behavior.
	WIPModeOff             = "off"
	WIPModeManualOnHandoff = "manual_on_handoff"
	WIPModeAutoOnPause     = "auto_on_pause"

	// DefaultSyncQuotaBytes is the default per-space relay blind mailbox storage quota (500MB).
	DefaultSyncQuotaBytes int64 = 500 * 1024 * 1024

	// DefaultAttachmentAgeDays limits initial baseline upload of historical attachments.
	DefaultAttachmentAgeDays = 30
)

// SyncConfig holds desktop-side distributed multi-device sync configuration persisted in AppSettings.
type SyncConfig struct {
	Enabled             bool   `json:"enabled"`
	MailboxKind         string `json:"mailboxKind,omitempty"`         // relay | webdav | s3
	RelayURL            string `json:"relayUrl,omitempty"`            // defaults to Connect.RelayURL
	WebDAVURL           string `json:"webdavUrl,omitempty"`           // e.g. https://dav.jianguoyun.com/dav/StarHelm
	WebDAVUsername      string `json:"webdavUsername,omitempty"`      // local-only
	WebDAVPassword      string `json:"webdavPassword,omitempty"`      // local-only secret
	HasWebDAVPassword   bool   `json:"hasWebdavPassword,omitempty"`   // sanitized indicator for UI
	PreferIntakeHost    bool   `json:"preferIntakeHost,omitempty"`    // prefer this PC as DingTalk/source intake lease holder
	SyncCredentials     bool   `json:"syncCredentials,omitempty"`     // opt-in E2EE credential sync (default false)
	AutoDeltaOnPause    bool   `json:"autoDeltaOnPause,omitempty"`    // auto upload encrypted workspace delta on pause/review/needs_me
	EnableLANHotSync    bool   `json:"enableLanHotSync,omitempty"`    // push hot ops over Connect LAN/Tailscale peers
	AttachmentMaxAgeDay int    `json:"attachmentMaxAgeDay,omitempty"` // default 30 days for baseline attachment sync
}

// DefaultSyncConfig returns safe defaults (OFF by default, credentials NOT synced).
func DefaultSyncConfig() SyncConfig {
	return SyncConfig{
		Enabled:             false,
		MailboxKind:         SyncMailboxRelay,
		RelayURL:            DefaultConnectRelayURL,
		SyncCredentials:     false,
		AutoDeltaOnPause:    true,
		EnableLANHotSync:    true,
		AttachmentMaxAgeDay: DefaultAttachmentAgeDays,
	}
}

// NormalizeSyncConfig fills sensible defaults without forcibly enabling sync.
func NormalizeSyncConfig(in *SyncConfig) SyncConfig {
	def := DefaultSyncConfig()
	if in == nil {
		return def
	}
	out := *in
	if out.MailboxKind == "" {
		out.MailboxKind = def.MailboxKind
	}
	if out.RelayURL == "" {
		out.RelayURL = def.RelayURL
	}
	if out.AttachmentMaxAgeDay <= 0 {
		out.AttachmentMaxAgeDay = def.AttachmentMaxAgeDay
	}
	return out
}

// EffectiveSyncConfig returns normalized SyncConfig on AppSettings.
func (s AppSettings) EffectiveSyncConfig() SyncConfig {
	return NormalizeSyncConfig(s.Sync)
}

// SyncSpaceMeta persists the local database's binding to one Sync Space (prevents cross-space mixing).
type SyncSpaceMeta struct {
	SpaceID          string    `json:"spaceId"`
	SpacePubKey      string    `json:"spacePubKey"`
	RecoveryXPub     string    `json:"recoveryXPub"`
	GroupEpoch       int       `json:"groupEpoch"`
	MailboxKind      string    `json:"mailboxKind"`
	SyncCredentials  bool      `json:"syncCredentials"`
	MachineGUIDHash  string    `json:"machineGuidHash"`
	HostID           string    `json:"hostId"`
	HostName         string    `json:"hostName"`
	EpochKeyB64      string          `json:"epochKey,omitempty"` // current epoch master key (stored securely locally, never exported in UI status)
	AccountID        string          `json:"accountId,omitempty"`
	LastGroup        *SyncSpaceGroup `json:"lastGroup,omitempty"` // last cryptographically verified group.json for trust continuity across restarts
	LastGCAt         *time.Time      `json:"lastGCAt,omitempty"`
	LastCompactionAt *time.Time      `json:"lastCompactionAt,omitempty"`
	UpdatedAt        time.Time       `json:"updatedAt"`
}

// SyncJoinIdentity is exported by a new host so an existing desktop_admin can approve it into group.json.
type SyncJoinIdentity struct {
	HostID       string `json:"hostId"`
	HostName     string `json:"hostName"`
	Role         string `json:"role"`
	PubKey       string `json:"pubKey"`
	X25519PubKey string `json:"x25519PubKey"`
	RequestCode  string `json:"requestCode"`
}

// SyncGroupMember describes one authorized device inside signed group.json.
type SyncGroupMember struct {
	HostID           string    `json:"hostId"`
	HostName         string    `json:"hostName,omitempty"`
	CustomName       string    `json:"customName,omitempty"`
	Role             string    `json:"role"` // desktop_admin | mobile_client
	PubKey           string    `json:"pubKey"`
	X25519PubKey     string    `json:"x25519PubKey,omitempty"` // for key-wrapping epoch master key
	AddedAt          time.Time `json:"addedAt"`
	AddedBy          string    `json:"addedBy,omitempty"`
	AccountID        string    `json:"accountId,omitempty"`
}

// WrappedEpochKey holds an EpochMasterKey encrypted to a member's or space recovery X25519 public key.
type WrappedEpochKey struct {
	EphemeralXPub string `json:"ephemeralXPub"`
	Nonce         string `json:"nonce"`
	Ciphertext    string `json:"ciphertext"`
}

// SyncSpaceGroup is the signed /spaces/<spaceId>/group.json manifest.
type SyncSpaceGroup struct {
	ProtocolMajor    int                        `json:"protocolMajor"`
	ProtocolMinor    int                        `json:"protocolMinor"`
	SpaceID          string                     `json:"spaceId"`
	SpacePubKey      string                     `json:"spacePubKey"`
	RecoveryXPub     string                     `json:"recoveryXPub"`
	Epoch            int                        `json:"epoch"`
	AccountID        string                     `json:"accountId,omitempty"`
	Members          []SyncGroupMember          `json:"members"`
	WrappedEpochKeys map[string]WrappedEpochKey `json:"wrappedEpochKeys"` // keyed by member hostId or "recovery"
	SignerHostID     string                     `json:"signerHostId"`     // member hostId or "root"
	SignerPubKey     string                     `json:"signerPubKey"`
	SignedAt         time.Time                  `json:"signedAt"`
	Signature        string                     `json:"signature"`
}

// TaskLocalRuntime holds strictly machine-local execution fields separated from the syncable Task ledger.
type TaskLocalRuntime struct {
	TaskID             string    `json:"taskId"`
	RepoPath           string    `json:"repoPath,omitempty"`
	WorkspacePath      string    `json:"workspacePath,omitempty"`
	SessionID          string    `json:"sessionId,omitempty"`
	OrcaPaneKey        string    `json:"orcaPaneKey,omitempty"`
	OrcaWorktreeID     string    `json:"orcaWorktreeId,omitempty"`
	LocalWorktreeDirty bool      `json:"localWorktreeDirty,omitempty"`
	UpdatedAt          time.Time `json:"updatedAt"`
}

// TaskRunProjection is the single-writer-per-run execution summary synced across hosts.
type TaskRunProjection struct {
	RunID             string       `json:"runId"`
	SyncKey           string       `json:"syncKey"`
	OwnerHostID       string       `json:"ownerHostId"`
	OwnerHostName     string       `json:"ownerHostName"`
	Status            TaskStatus   `json:"status"`
	Phase             string       `json:"phase,omitempty"`
	StationID         StationID    `json:"stationId,omitempty"`
	RepoCanonicalID   string       `json:"repoCanonicalId,omitempty"`
	RepoName          string       `json:"repoName,omitempty"`
	BranchName        string       `json:"branchName,omitempty"`
	BaseCommitSHA     string       `json:"baseCommitSha,omitempty"`
	DeltaBlobSHA256   string       `json:"deltaBlobSha256,omitempty"`
	WIPBranchName     string       `json:"wipBranchName,omitempty"`
	LatestProgress    string       `json:"latestProgress,omitempty"`
	HandoffContext    string       `json:"handoffContext,omitempty"`
	Files             []FileChange `json:"files,omitempty"`
	CheckpointSummary string       `json:"checkpointSummary,omitempty"`
	CheckpointID      string       `json:"checkpointId,omitempty"`
	StartedAt         *time.Time   `json:"startedAt,omitempty"`
	HeartbeatAt       time.Time    `json:"heartbeatAt"`
	UpdatedAt         time.Time    `json:"updatedAt"`
	HLC               string       `json:"hlc,omitempty"`
	ConflictPaused    bool         `json:"conflictPaused,omitempty"`
}

// LifecycleBundle is the atomic LWW composite field for strongly-coupled Task lifecycle attributes.
type LifecycleBundle struct {
	Status           TaskStatus `json:"st"`
	ShelvedFrom      TaskStatus `json:"shelvedFrom,omitempty"`
	ShelvedAt        *time.Time `json:"shelvedAt,omitempty"`
	ShelvedUntil     *time.Time `json:"shelvedUntil,omitempty"`
	EndedFrom        TaskStatus `json:"endedFrom,omitempty"`
	EndedAt          *time.Time `json:"endedAt,omitempty"`
	ManuallyReopened bool       `json:"manuallyReopened,omitempty"`
	ManuallyArchived bool       `json:"manuallyArchived,omitempty"`
	CompletedAt      *time.Time `json:"completedAt,omitempty"`
}

// SyncOp represents one causal field-level mutation recorded in sync_ops.
type SyncOp struct {
	OpID       string    `json:"opId"`
	HLC        string    `json:"hlc"`
	HostID     string    `json:"hostId"`
	EntityType string    `json:"entityType"` // task | run | writeback | tombstone | alias | code_review | automation | chat | setting | blob_ref
	EntityKey  string    `json:"entityKey"`  // canonical sync_key
	Field      string    `json:"field"`
	OpKind     string    `json:"opKind"` // set | add | remove
	ValueJSON  string    `json:"valueJson"`
	Uploaded   bool      `json:"uploaded,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
}

// SyncTombstone prevents deleted external or local entities from resurrecting across hosts.
type SyncTombstone struct {
	EntityType string    `json:"entityType"`
	SyncKey    string    `json:"syncKey"`
	DeletedHLC string    `json:"deletedHlc"`
	DeletedAt  time.Time `json:"deletedAt"`
}

// TaskAlias maps a duplicate/merged sync_key onto its canonical sync_key.
type TaskAlias struct {
	AliasKey     string `json:"aliasKey"`
	CanonicalKey string `json:"canonicalKey"`
	Reason       string `json:"reason,omitempty"`
	HLC          string `json:"hlc"`
}

// SyncCursor tracks the latest processed chunk and snapshot per remote peer host.
type SyncCursor struct {
	HostID       string    `json:"hostId"`
	HostName     string    `json:"hostName,omitempty"`
	LastChunk    string    `json:"lastChunk,omitempty"`
	LastSnapshot string    `json:"lastSnapshot,omitempty"`
	LastSeenAt   time.Time `json:"lastSeenAt"`
}

// LocalRepoMapping maps a cross-machine canonical git remote ID to a local directory path.
type LocalRepoMapping struct {
	RepoCanonicalID string    `json:"repoCanonicalId"`
	RepoName        string    `json:"repoName"`
	LocalPath       string    `json:"localPath"`
	WIPBranchMode   string    `json:"wipBranchMode"` // off | manual_on_handoff | auto_on_pause
	UpdatedAt       time.Time `json:"updatedAt"`
}

// SyncPeerStation describes one AI station advertised by a peer host in its profile.
type SyncPeerStation struct {
	ID           StationID `json:"id"`
	Name         string    `json:"name"`
	Ready        bool      `json:"ready"`
	DefaultModel string    `json:"defaultModel,omitempty"`
	SubAgents    []string  `json:"subAgents,omitempty"`
}

// SyncPeerRepo describes one mapped code repository advertised by a peer host.
type SyncPeerRepo struct {
	CanonicalID string `json:"canonicalId"`
	Name        string `json:"name"`
}

// SyncPeerProfile is the decrypted hosts/<hostId>/profile.enc summary.
type SyncPeerProfile struct {
	HostID              string            `json:"hostId"`
	HostName            string            `json:"hostName"`
	Role                string            `json:"role"`
	Online              bool              `json:"online,omitempty"`
	ConnectEnabled      *bool             `json:"connectEnabled,omitempty"`
	MobileConnectEnabled *bool            `json:"mobileConnectEnabled,omitempty"`
	ActiveRuns          int               `json:"activeRuns,omitempty"`
	MaxConcurrency      int               `json:"maxConcurrency,omitempty"`
	LastHeartbeat       time.Time         `json:"lastHeartbeat"`
	ConnectRoutes       []string          `json:"connectRoutes,omitempty"`
	MappedRepos         []string          `json:"mappedRepos,omitempty"`
	ReadyStations       []SyncPeerStation `json:"readyStations,omitempty"`
	RepoEntries         []SyncPeerRepo    `json:"repoEntries,omitempty"`
	AppVersion          string            `json:"appVersion,omitempty"`
	UpdateState         string            `json:"updateState,omitempty"`
	UpdateProgress      int               `json:"updateProgress,omitempty"`
	UpdateTargetVersion string            `json:"updateTargetVersion,omitempty"`
	UpdateError         string            `json:"updateError,omitempty"`
	UpdateUpdatedAt     time.Time         `json:"updateUpdatedAt,omitempty"`
}

// RemoteUpdateCommand instructs a target host to trigger self-update via the encrypted sync mailbox channel.
type RemoteUpdateCommand struct {
	RequestID           string    `json:"requestId"`
	TargetHostID        string    `json:"targetHostId"`
	TargetVersion       string    `json:"targetVersion,omitempty"`
	Force               bool      `json:"force,omitempty"`
	RequestedByHostID   string    `json:"requestedByHostId,omitempty"`
	RequestedByHostName string    `json:"requestedByHostName,omitempty"`
	RequestedAt         time.Time `json:"requestedAt"`
	ExpiresAt           time.Time `json:"expiresAt"`
}

// SyncDryRunPreview summarizes what will happen when a host with existing data joins a Sync Space.
type SyncDryRunPreview struct {
	SpaceID               string `json:"spaceId"`
	LocalTaskCount        int    `json:"localTaskCount"`
	RemoteTaskCount       int    `json:"remoteTaskCount"`
	MatchedExternalTasks  int    `json:"matchedExternalTasks"`
	LocalOnlyTasksKept    int    `json:"localOnlyTasksKept"`
	RemoteOnlyTasksAdded  int    `json:"remoteOnlyTasksAdded"`
	DingTalkDupsMerged    int    `json:"dingTalkDupsMerged"`
	StatusConflicts       int    `json:"statusConflicts"`
	WritebackKeysMerged   int    `json:"writebackKeysMerged"`
	AttachmentsDeferred   int    `json:"attachmentsDeferred"`
}

// MachineCloneNotice is surfaced when a portable/copied Data directory is opened on a different OS machine.
type MachineCloneNotice struct {
	ExpectedHash string `json:"expectedHash"`
	ActualHash   string `json:"actualHash"`
	OldHostID    string `json:"oldHostId"`
	SpaceID      string `json:"spaceId"`
}

// SyncStatus reports live distributed sync status for Desktop Settings UI & Snapshot.
type SyncStatus struct {
	Enabled             bool                `json:"enabled"`
	SpaceID             string              `json:"spaceId,omitempty"`
	HostID              string              `json:"hostId,omitempty"`
	HostName            string              `json:"hostName,omitempty"`
	GroupEpoch          int                 `json:"groupEpoch,omitempty"`
	MailboxKind         string              `json:"mailboxKind,omitempty"`
	MailboxReachable    bool                `json:"mailboxReachable"`
	State               string              `json:"state"` // disabled | syncing | idle | offline | quota_exceeded | frozen | clone_conflict | upgrade_required | error
	LastError           string              `json:"lastError,omitempty"`
	PendingOps          int                 `json:"pendingOps"`
	LastSyncAt          *time.Time          `json:"lastSyncAt,omitempty"`
	UsedBytes           int64               `json:"usedBytes,omitempty"`
	QuotaBytes          int64               `json:"quotaBytes,omitempty"`
	Members                 []SyncGroupMember   `json:"members,omitempty"`
	MemberAliases           map[string]string   `json:"memberAliases,omitempty"`
	PreferredExecHostID     string              `json:"preferredExecHostId,omitempty"`
	PreferredExecHostOnline bool                `json:"preferredExecHostOnline,omitempty"`
	ExecMode                string              `json:"execMode,omitempty"`
	ExecHostOrder           []string            `json:"execHostOrder,omitempty"`
	ActiveExecHostID        string              `json:"activeExecHostId,omitempty"`
	Peers                   []SyncPeerProfile   `json:"peers,omitempty"`
	RepoMappings        []LocalRepoMapping  `json:"repoMappings,omitempty"`
	CloneNotice         *MachineCloneNotice `json:"cloneNotice,omitempty"`
	ClockSkewWarning    string              `json:"clockSkewWarning,omitempty"`
	MailboxMigratedTo   string              `json:"mailboxMigratedTo,omitempty"`
}

// SyncPairingSession holds an ephemeral QR / token payload for adding a new desktop to an existing Sync Space.
type SyncPairingSession struct {
	PairURI     string    `json:"pairUri"`
	QRDataURL   string    `json:"qrDataUrl,omitempty"`
	SpaceID     string    `json:"spaceId"`
	HostID      string    `json:"hostId"`
	ExpiresAt   time.Time `json:"expiresAt"`
}

// WorkspaceDeltaFile represents one untracked new text file captured inside a Workspace Delta Bundle.
type WorkspaceDeltaFile struct {
	RelPath string `json:"relPath"` // always POSIX '/' separated
	Mode    uint32 `json:"mode"`
	Content []byte `json:"content"`
}

// WorkspaceDeltaBundle captures tracked git diff + filtered untracked text files relative to a remote merge-base.
type WorkspaceDeltaBundle struct {
	Version         int                  `json:"version"`
	RepoCanonicalID string               `json:"repoCanonicalId"`
	BranchName      string               `json:"branchName,omitempty"`
	BaseCommitSHA   string               `json:"baseCommitSha"`
	TrackedDiff     string               `json:"trackedDiff"`
	UntrackedFiles  []WorkspaceDeltaFile `json:"untrackedFiles,omitempty"`
	SkippedFiles    []string             `json:"skippedFiles,omitempty"`
	CreatedAt       time.Time            `json:"createdAt"`
}

// SyncLeaseToken represents an opaque handle to a held distributed lease.
type SyncLeaseToken struct {
	LogicalName string
	ObjectKey   string
	ETag        string
	ClaimID     string `json:"claimId,omitempty"`
	OwnerHostID string
	ExpiresAtMs int64
}

// SyncCoordinator is the narrow zero-cycle interface consumed by Scheduler, CodeReview, and Connect.
type SyncCoordinator interface {
	IsEnabled() bool
	SelfHostID() string
	SelfHostName() string
	SpaceID() string
	Status(ctx context.Context) *SyncStatus

	// AcquireLease acquires a zero-knowledge HMAC-named lease; returns (token, true, nil) when won,
	// or (nil, false, err) when held by another active host. When sync is disabled, always returns (nil, true, nil).
	AcquireLease(ctx context.Context, logicalName, runID string, ttl time.Duration) (*SyncLeaseToken, bool, error)
	RenewLease(ctx context.Context, tok *SyncLeaseToken, ttl time.Duration) error
	ReleaseLease(ctx context.Context, tok *SyncLeaseToken) error
	IsLeaseHeldBySelf(logicalName string) bool

	// PublishTaskRun updates this host's single-writer execution projection and triggers fast sync.
	PublishTaskRun(ctx context.Context, run TaskRunProjection) error
	// UploadWorkspaceDelta packages and encrypts a local git workspace delta into blobs/<sha256>.enc.
	UploadWorkspaceDelta(ctx context.Context, repoDir string) (blobSHA256 string, baseCommitSHA string, canonicalRepoID string, err error)
	// HandoffTaskToLocal acquires the task lease and restores the latest encrypted delta into an isolated worktree.
	HandoffTaskToLocal(ctx context.Context, taskID string) (worktreePath string, handoffContext string, err error)
	// IngestHotOps applies ops received over LAN/Tailscale Connect peer fast-path.
	IngestHotOps(ctx context.Context, ops []SyncOp) (int, error)
	// NotifyLocalWrite wakes the debounced chunk uploader after local mutations.
	NotifyLocalWrite()
	// FlushPendingOps performs a bounded flush on graceful shutdown.
	FlushPendingOps(ctx context.Context) error
	// OnSystemWake triggers immediate sync catch-up after OS sleep/hibernate.
	OnSystemWake(ctx context.Context)
}

