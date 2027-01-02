package domain

import (
	"strings"
	"time"
)

// TaskStatus defines the 9 main states + archived from §4.4 / §4.10.
type TaskStatus string

const (
	StatusInbox     TaskStatus = "inbox"
	StatusQueued    TaskStatus = "queued"
	StatusRunning   TaskStatus = "running"
	StatusNeedsMe   TaskStatus = "needs_me"
	StatusPaused    TaskStatus = "paused"
	StatusReview    TaskStatus = "review"
	StatusShelved   TaskStatus = "shelved"
	StatusDone      TaskStatus = "done"
	StatusFailed    TaskStatus = "failed"
	StatusCancelled TaskStatus = "cancelled"
	StatusArchived  TaskStatus = "archived"
)

// OccupiesSlot reports whether this status holds one of the active concurrency slots (§4.3).
func (s TaskStatus) OccupiesSlot() bool {
	return s == StatusRunning || s == StatusNeedsMe
}

// WritebackStatus tracks independent writeback lifecycle for completed tasks (§4.7).
type WritebackStatus string

const (
	WritebackNone      WritebackStatus = "none"
	WritebackPending   WritebackStatus = "pending"
	WritebackSucceeded WritebackStatus = "succeeded"
	WritebackFailed    WritebackStatus = "failed"
)

// PermissionMode defines the 3 execution permission tiers (§4.3).
type PermissionMode string

const (
	PermReadOnly        PermissionMode = "readonly"
	PermEditable        PermissionMode = "editable"
	PermAutonomousLocal PermissionMode = "autonomous_local"
)

// IsolationPolicy defines source write-permission isolation (§4.9).
type IsolationPolicy string

const (
	IsolationHardDeny   IsolationPolicy = "hard_deny"
	IsolationPromptGate IsolationPolicy = "prompt_gate"
	IsolationFull       IsolationPolicy = "full_isolation"
	IsolationAllowWrite IsolationPolicy = "allow_write"
)

// StationID identifies one of the built-in agent engines or a user-defined custom station ("custom:<id>").
type StationID string

const (
	StationCloudAI         StationID = "cloud_ai"
	StationClaude          StationID = "claude"
	StationOrca            StationID = "orca"
	StationAgy             StationID = "agy"
	StationT3Code          StationID = "t3code"
	StationCodex           StationID = "codex"
	StationCursor          StationID = "cursor"
	StationDeepSeekHarness StationID = "deepseek_harness"
)

const CustomStationPrefix = "custom:"

// IsCustomStationID reports whether id refers to a user-defined custom agent station.
func IsCustomStationID(id StationID) bool {
	return strings.HasPrefix(string(id), CustomStationPrefix) && len(string(id)) > len(CustomStationPrefix)
}

// CustomAgentIDFromStation extracts the underlying CustomAgentConfig.ID from a custom StationID.
func CustomAgentIDFromStation(id StationID) string {
	return strings.TrimPrefix(string(id), CustomStationPrefix)
}

// StationIDForCustomAgent builds the canonical StationID for a custom agent config ID.
func StationIDForCustomAgent(agentID string) StationID {
	return StationID(CustomStationPrefix + strings.TrimSpace(agentID))
}

// DefaultBuiltinTools lists the built-in tool names exposed by StarHelm's custom agent tool loop.
func DefaultBuiltinTools() []string {
	return []string{"read_file", "write_file", "edit_file", "list_dir", "search_files", "run_command"}
}

// SourceKind identifies where a task originated.
type SourceKind string

const (
	SourceDida          SourceKind = "dida365"
	SourceDingTalkDida  SourceKind = "dingtalk_dida"
	SourceYunxiao       SourceKind = "yunxiao"
	SourceLocal         SourceKind = "local"

	// OfficialYunxiaoMCPEndpoint is Alibaba Cloud Yunxiao's hosted Streamable HTTP MCP service
	// (no local Magpie or Node.js gateway required; authenticates directly with a Yunxiao PAT).
	OfficialYunxiaoMCPEndpoint = "https://openapi-rdc.aliyuncs.com/ai/mcp"
	// OfficialYunxiaoPATURL is the official Yunxiao Personal Access Token management page.
	OfficialYunxiaoPATURL = "https://account-devops.aliyun.com/settings/personalAccessToken"
)

// TaskField holds structured key/value context parsed from source descriptions.
type TaskField struct {
	Key   string `json:"k"`
	Value string `json:"v"`
}

// FileChange records a modified file in a run summary.
type FileChange struct {
	Path string `json:"name"`
	Add  string `json:"add"`
	Del  string `json:"del"`
}

// BatchSubtask represents a sub-item when multiple inbox items are merged into a single run.
type BatchSubtask struct {
	TaskID    string `json:"id"`
	Title     string `json:"title"`
	SourceLbl string `json:"srcLbl"`
	Done      bool   `json:"done"`
	Writeback string `json:"wb,omitempty"`
	IsHost    bool   `json:"isHost,omitempty"`  // true when representing the original single task promoted in-place
	AddedAt   string `json:"addedAt,omitempty"` // RFC3339 timestamp when dynamically appended
}

// DynamicSubtaskResult reports the updated task and agent notification outcome after appending or removing subtasks.
type DynamicSubtaskResult struct {
	Task         *Task  `json:"task,omitempty"`
	NotifyStatus string `json:"notifyStatus"` // sent_live | resumed | queued_updated | recorded_only | not_needed
	NotifyHint   string `json:"notifyHint"`
}

// Checkpoint represents an active human-in-the-loop question, permission request, or high-risk gate (§4.5).
type Checkpoint struct {
	ID          string     `json:"id"`
	TaskID      string     `json:"taskId"`
	RunID       string     `json:"runId"`
	Kind        string     `json:"kind"` // question | permission | high_risk | failure
	Title       string     `json:"title"`
	Prompt      string     `json:"prompt"`
	Context     string     `json:"context,omitempty"`
	Command     string     `json:"command,omitempty"`
	Options     []string   `json:"options,omitempty"`
	MultiSelect bool       `json:"multiSelect,omitempty"`
	HighRisk    bool       `json:"highRisk"`
	CreatedAt   time.Time  `json:"createdAt"`
	ResolvedAt  *time.Time `json:"resolvedAt,omitempty"`
	Resolution  string     `json:"resolution,omitempty"`
}

// StepEvent is a single structured trace line emitted during agent execution (§4.4).
type StepEvent struct {
	ID        int64     `json:"id"`
	TaskID    string    `json:"taskId"`
	RunID     string    `json:"runId"`
	Timestamp string    `json:"ts"`
	Kind      string    `json:"kind"` // THINK | TOOL | CMD | OUT | USER | SYSTEM
	Title     string    `json:"title"`
	Diff      string    `json:"diff,omitempty"`
	Raw       string    `json:"raw,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

// Attachment is an isolated read-only file bound to a task (§4.6).
type Attachment struct {
	ID         string    `json:"id"`
	TaskID     string    `json:"taskId"`
	Name       string    `json:"name"`
	StoredPath string    `json:"storedPath"`
	SizeBytes  int64     `json:"sizeBytes"`
	MimeType   string    `json:"mimeType,omitempty"`
	Delivered  bool      `json:"delivered"`
	BlobSHA256 string    `json:"blobSha256,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
}

// TaskComment records a comment/remark from Dida365, Yunxiao, or local notes.
type TaskComment struct {
	ID            string `json:"id"`
	Author        string `json:"author,omitempty"`
	AuthorID      string `json:"authorId,omitempty"`
	Content       string `json:"content"`
	CreatedAt     string `json:"createdAt,omitempty"`
	CreatedAtMs   int64  `json:"createdAtMs,omitempty"`
	Source        string `json:"source,omitempty"`        // dida365 | yunxiao | local
	SourceMsgID   string `json:"sourceMsgId,omitempty"`   // owning DingTalk messageId for exact progress dedup
	IsMine        bool   `json:"isMine,omitempty"`        // true when authored by the current logged-in user
	ReplyToID     string `json:"replyToId,omitempty"`     // parent/quoted comment ID
	ReplyToAuthor string `json:"replyToAuthor,omitempty"` // quoted author name
	Edited        bool   `json:"edited,omitempty"`
}

// TaskStatusOption describes an available remote workflow status (e.g., Yunxiao workflow or Dida status).
type TaskStatusOption struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Category string `json:"category,omitempty"`
	Final    bool   `json:"final,omitempty"`
}

// TaskMemberOption describes a selectable assignee/member from the source tool.
type TaskMemberOption struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Username string `json:"username,omitempty"`
	Role     string `json:"role,omitempty"`
}

// LinkedContext represents a cross-source or cross-conversation item correlated into a task
// during its lifecycle (e.g. a DingTalk discussion mentioning a Yunxiao task, a Yunxiao work item
// bound to a DingTalk/local task, or a cross-group DingTalk follow-up).
type LinkedContext struct {
	ID            string        `json:"id"`                      // stable deterministic ID (e.g. "lc_dt_..." or "lc_yx_...")
	Kind          string        `json:"kind"`                    // "dingtalk" | "yunxiao"
	State         string        `json:"state"`                   // "confirmed" | "suggested" | "dismissed"
	MatchType     string        `json:"matchType,omitempty"`     // "issue_key" | "same_conv" | "semantic" | "manual"
	Confidence    float64       `json:"confidence,omitempty"`    // 0..1 match confidence
	Reason        string        `json:"reason,omitempty"`        // short human-readable reason (e.g. "提及单号 WTFP-2041")
	Title         string        `json:"title,omitempty"`         // Yunxiao title or DingTalk conversation/topic title
	Summary       string        `json:"summary,omitempty"`       // concise content excerpt / latest update
	Detail        string        `json:"detail,omitempty"`        // full body (expanded DingTalk message or Yunxiao desc + comments)
	Author        string        `json:"author,omitempty"`        // sender or Yunxiao assignee/creator
	Channel       string        `json:"channel,omitempty"`       // DingTalk group/DM name or Yunxiao project name
	SourceRef     string        `json:"sourceRef,omitempty"`     // Yunxiao serial (e.g. "WTFP-2041") or DingTalk "cid:msgId"
	ExternalID    string        `json:"externalId,omitempty"`    // Yunxiao workitem UUID or DingTalk msgId
	RemoteURL     string        `json:"remoteUrl,omitempty"`     // Yunxiao workitem URL or DingTalk link
	RemoteStatus  string        `json:"remoteStatus,omitempty"`  // Yunxiao workitem status (kept fresh by sync)
	CID           string        `json:"cid,omitempty"`           // DingTalk conversation ID
	MsgID         string        `json:"msgId,omitempty"`         // DingTalk message ID
	CommentCount  int           `json:"commentCount,omitempty"`  // Yunxiao synced comment count
	LastCommentID string        `json:"lastCommentId,omitempty"` // Yunxiao latest synced comment key
	Media         []SourceMedia `json:"media,omitempty"`         // attached DingTalk/Yunxiao screenshots or files
	OccurredAt    string        `json:"occurredAt,omitempty"`    // original message or workitem time
	LinkedAt      time.Time     `json:"linkedAt"`
	UpdatedAt     time.Time     `json:"updatedAt,omitempty"`
	FedToAgentAt  *time.Time    `json:"fedToAgentAt,omitempty"` // non-nil once user sent this context to the agent
}

// SourceMedia represents an image or file attachment originating from Yunxiao, Dida365, or DingTalk.
type SourceMedia struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Kind       string `json:"kind"` // image | file
	MimeType   string `json:"mimeType,omitempty"`
	SizeBytes  int64  `json:"sizeBytes,omitempty"`
	Source     string `json:"source,omitempty"`     // yunxiao | dida365 | dingtalk
	RemoteID    string `json:"remoteId,omitempty"`    // Yunxiao fileId/attachmentId, Dida attachmentId, DingTalk mediaId/fileId
	RemoteURL   string `json:"remoteUrl,omitempty"`   // Direct or temporary download URL
	RemoteCID   string `json:"remoteCid,omitempty"`   // Owning DingTalk conversationId (needed when media comes from a follow-up/context message)
	RemoteMsgID string `json:"remoteMsgId,omitempty"` // Owning DingTalk messageId (dws requires exact owning messageId to download)
	LocalPath   string `json:"localPath,omitempty"`   // Cached local file path inside StarHelm Data/tasks/<id>/source_media
	BlobSHA256  string `json:"blobSha256,omitempty"`  // E2EE Relay/WebDAV blob SHA-256 for seamless cross-device hydration
	PreviewURL  string `json:"previewUrl,omitempty"`  // Bounded data: URI populated on demand for image thumbnails/lightbox
	Inline      bool   `json:"inline,omitempty"`      // True when embedded directly inside description/comment text (do not duplicate in attachment shelf)
}

// TaskRemoteMeta returns tool-specific editable metadata (comments, workflow statuses, assignable members, source media).
type TaskRemoteMeta struct {
	TaskID           string             `json:"taskId"`
	Source           SourceKind         `json:"source"`
	Description      string             `json:"description,omitempty"`
	Comments         []TaskComment      `json:"comments"`
	SourceMedia      []SourceMedia      `json:"sourceMedia,omitempty"`
	Statuses         []TaskStatusOption `json:"statuses,omitempty"`
	Members          []TaskMemberOption `json:"members,omitempty"`
	CurrentStatus    string             `json:"currentStatus,omitempty"`
	CurrentStatusID  string             `json:"currentStatusId,omitempty"`
	CurrentAssignee  string             `json:"currentAssignee,omitempty"`
	SupportsAssignee bool               `json:"supportsAssignee"`
	SupportsStatus   bool               `json:"supportsStatus"`
	SupportsStartDue bool               `json:"supportsStartDue"`
	SupportsTags     bool               `json:"supportsTags"`
	SupportsProgress bool               `json:"supportsProgress"`
	SupportsPriority bool               `json:"supportsPriority"`
	Notice           string             `json:"notice,omitempty"`
}

// TaskEditRequest carries comprehensive editable fields for Dida365, Yunxiao, or local tasks.
type TaskEditRequest struct {
	TaskID       string   `json:"taskId"`
	Title        string   `json:"title"`
	Description  string   `json:"description"`
	ExtraNotes   string   `json:"extraNotes,omitempty"`
	StartAt      string   `json:"startAt,omitempty"`
	Due          string   `json:"due,omitempty"`
	Priority     int      `json:"priority"`
	Tags         []string `json:"tags,omitempty"`
	Assignee        string   `json:"assignee,omitempty"`
	AssigneeID      string   `json:"assigneeId,omitempty"`
	ReclaimToSelf   bool     `json:"reclaimToSelf,omitempty"`
	StatusID        string   `json:"statusId,omitempty"`
	StatusName      string   `json:"statusName,omitempty"`
	Progress            int      `json:"progress,omitempty"`
	HasProgress         bool     `json:"hasProgress,omitempty"`
	PreserveOmittedBody bool     `json:"preserveOmittedBody,omitempty"`
	AsyncRemoteSync     bool     `json:"asyncSync,omitempty"`
	Lean                bool     `json:"lean,omitempty"`
}

// SourceNoticeEvent records a verified remote source notification so ignored notices
// remain auditable in history and can be restored or acted on later.
type SourceNoticeEvent struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"` // completed | deleted | reassigned | filtered | reopened | progress | updated | closed_at_source
	StatusName string    `json:"statusName,omitempty"`
	Assignee   string    `json:"assignee,omitempty"`
	Message    string    `json:"message"`
	Dismissed  bool      `json:"dismissed,omitempty"`
	CreatedAt  time.Time `json:"createdAt"`
}

// Task is the unified card record persisted in SQLite (§4.2–§4.8).
// QueuedMessage is a user follow-up message queued to auto-send FIFO once the current turn completes.
type QueuedMessage struct {
	ID        string    `json:"id"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"createdAt"`
}

type Task struct {
	ID                   string          `json:"id"`
	SyncKey              string          `json:"syncKey,omitempty"`
	Source               SourceKind      `json:"source"`
	ExternalID           string          `json:"externalId"`
	SourceProjectID      string          `json:"sourceProjectId,omitempty"`
	SourceProject        string          `json:"sourceProject,omitempty"`
	SourceOrgID          string          `json:"sourceOrgId,omitempty"`
	SourceLabel          string          `json:"srcLbl"`
	SourceURL            string          `json:"sourceUrl,omitempty"`
	SourceStatus         string          `json:"sourceStatus,omitempty"`
	SourceStatusID       string          `json:"sourceStatusId,omitempty"`
	SourceWorkItemTypeID string          `json:"sourceWorkItemTypeId,omitempty"`
	SourceRequester      string          `json:"sourceRequester,omitempty"`
	SourceChannel        string          `json:"sourceChannel,omitempty"`
	SourceAssignee       string          `json:"sourceAssignee,omitempty"`
	SourceAssigneeID     string          `json:"sourceAssigneeId,omitempty"`
	SourceCreatedAt      string          `json:"sourceCreatedAt,omitempty"`
	SourceCategory       string          `json:"sourceCategory,omitempty"`
	SourceChanged        bool                `json:"sourceChanged"`
	SourceUpdateMsg      string              `json:"sourceUpdateMsg,omitempty"`
	DismissedSourceSig   string              `json:"dismissedSourceSig,omitempty"`
	SourceEvents         []SourceNoticeEvent `json:"sourceEvents,omitempty"`
	LinkedContexts       []LinkedContext     `json:"linkedContexts,omitempty"`
	DingTalkAnchor       string              `json:"dingTalkAnchor,omitempty"`
	DingTalkCat          string          `json:"dingTalkCat,omitempty"`
	DingTalkConvType     string          `json:"dingTalkConvType,omitempty"` // group | dm
	DingTalkSenderID     string          `json:"dingTalkSenderId,omitempty"` // original sender openDingTalkId

	Title           string          `json:"title"`
	Description     string          `json:"description,omitempty"`
	Priority        int             `json:"priority"` // 0=none,1=low,3=med,5=high
	StartAt         string          `json:"startAt,omitempty"`
	DueAt           string          `json:"due,omitempty"`
	Tags            []string        `json:"tags,omitempty"`
	Progress        int             `json:"progress,omitempty"`
	Fields          []TaskField     `json:"fields,omitempty"`
	Comments        []TaskComment   `json:"comments,omitempty"`
	SourceMedia     []SourceMedia   `json:"sourceMedia,omitempty"`
	LatestProgress  string          `json:"latestProgress,omitempty"`

	Status              TaskStatus       `json:"st"`
	ShelvedFrom         TaskStatus       `json:"shelvedFrom,omitempty"`
	ShelvedAt           *time.Time       `json:"shelvedAt,omitempty"`
	ShelvedUntil        *time.Time       `json:"shelvedUntil,omitempty"`
	EndedFrom           TaskStatus       `json:"endedFrom,omitempty"`
	EndedAt             *time.Time       `json:"endedAt,omitempty"`
	ManuallyReopened    bool             `json:"manuallyReopened,omitempty"`
	ScheduledDispatchAt *time.Time       `json:"scheduledDispatchAt,omitempty"`
	ScheduledDispatch   *DispatchRequest `json:"scheduledDispatch,omitempty"`
	Pinned              bool             `json:"pinned,omitempty"`
	Starred             bool             `json:"starred,omitempty"`
	ManuallyArchived    bool             `json:"manuallyArchived,omitempty"`
	HandedOffTo         string           `json:"handedOffTo,omitempty"`
	HandedOffToID       string           `json:"handedOffToId,omitempty"`
	HandedOffAt         *time.Time       `json:"handedOffAt,omitempty"`
	QueueOrder       int             `json:"queueOrder"`
	StationID       StationID       `json:"bay,omitempty"`
	StationName     string          `json:"bayName,omitempty"`
	OwnerHostID     string          `json:"ownerHostId,omitempty"`
	OwnerHostName   string          `json:"ownerHostName,omitempty"`
	TargetHostID    string          `json:"targetHostId,omitempty"`
	ActiveRunID     string          `json:"activeRunId,omitempty"`
	SessionID       string          `json:"sessionId,omitempty"`
	OrcaPaneKey     string          `json:"orcaPaneKey,omitempty"`
	OrcaSessionID   string          `json:"orcaSessionId,omitempty"`
	OrcaWorktreeID  string          `json:"orcaWorktreeId,omitempty"`
	OrcaResumeCmd          string          `json:"orcaResumeCmd,omitempty"`
	ExternalTranscriptPath string          `json:"externalTranscriptPath,omitempty"`
	SubAgent               string          `json:"subAgent,omitempty"`
	Detachable      bool            `json:"detachable"`

	RepoPath        string          `json:"repoPath,omitempty"`
	RepoLabel       string          `json:"repo,omitempty"`
	WorkspacePath   string          `json:"workspacePath,omitempty"`
	BranchName      string          `json:"branchName,omitempty"`
	IsCodeTask      bool            `json:"isCodeTask"`
	PermissionMode  PermissionMode  `json:"mode,omitempty"`
	Model           string          `json:"model,omitempty"`
	Effort          string          `json:"effort,omitempty"`  // "" | low | medium | high | xhigh | max
	Sandbox         string          `json:"sandbox,omitempty"` // "" (follow mode) | on | off
	ExtraNotes      string          `json:"extraNotes,omitempty"`

	Phase           string          `json:"phase,omitempty"`
	ElapsedSec      int             `json:"sec"`
	StartedAt       *time.Time      `json:"startedAt,omitempty"`
	Stalled         bool            `json:"stalled"`
	LastOutputAt    *time.Time      `json:"lastOutputAt,omitempty"`
	NeedsMeSince    *time.Time      `json:"needsMeSince,omitempty"`

	Summary         string          `json:"summary,omitempty"`
	VerifyResult    string          `json:"verifyResult,omitempty"`
	Caveats         string          `json:"caveats,omitempty"`
	ArtifactRef     string          `json:"artifactRef,omitempty"`
	WritebackDraft  string          `json:"wb,omitempty"`
	WritebackStatus WritebackStatus `json:"writebackStatus"`
	WritebackError  string          `json:"writebackError,omitempty"`
	WritebackKey    string          `json:"writebackKey,omitempty"`
	LastError       string          `json:"lastError,omitempty"`

	Files           []FileChange    `json:"files,omitempty"`
	FileCount       int             `json:"fileCount,omitempty"`
	Subtasks        []BatchSubtask  `json:"subtasks,omitempty"`
	ParentBatchID   string          `json:"parentBatchId,omitempty"`

	// Smart orchestration, safety baseline, cross-review, DevOps & rework tracking
	DependsOnTaskID   string             `json:"dependsOnTaskId,omitempty"`
	AutoDispatchOnDep bool               `json:"autoDispatchOnDep,omitempty"`
	HandoffContext    string             `json:"handoffContext,omitempty"`
	UseWorktree       bool               `json:"useWorktree,omitempty"`
	Baseline          *WorkspaceBaseline `json:"baseline,omitempty"`
	AutoCrossReview   bool               `json:"autoCrossReview,omitempty"`
	CrossReviewStatus string             `json:"crossReviewStatus,omitempty"` // "" | running | passed | issues
	ReviewFindings    []ReviewFinding    `json:"reviewFindings,omitempty"`
	ReworkCount       int                `json:"reworkCount,omitempty"`
	ReworkHistory     []ReworkRecord     `json:"reworkHistory,omitempty"`
	QueuedMessages    []QueuedMessage    `json:"queuedMessages,omitempty"`
	CheckpointWaitSec int                `json:"checkpointWaitSec,omitempty"`
	DevOps            *DevOpsStatus      `json:"devOps,omitempty"`
	Release           *ReleaseRecord     `json:"release,omitempty"`
	SplitChildren      []SplitChildRecord `json:"splitChildren,omitempty"`
	SplitReviewed      bool               `json:"splitReviewed,omitempty"`
	SplitReviewNote    string             `json:"splitReviewNote,omitempty"`
	SplitReadyPrompted bool               `json:"splitReadyPrompted,omitempty"`

	// Hydrated views (loaded alongside Task for UI snapshots)
	Steps            []StepEvent  `json:"steps,omitempty"`
	Attachments      []Attachment `json:"attachments,omitempty"`
	ActiveCheckpoint *Checkpoint  `json:"activeCheckpoint,omitempty"`
	LiveScreen       string       `json:"liveScreen,omitempty"`
	ScreenBlobSHA256 string       `json:"screenBlobSha256,omitempty"` // E2EE gzipped terminal screen blob SHA-256 for cross-device viewing
	StepsBlobSHA256  string       `json:"stepsBlobSha256,omitempty"`  // E2EE gzipped execution steps blob SHA-256 for cross-device stream view
	DiffsBlobSHA256  string       `json:"diffsBlobSha256,omitempty"`  // E2EE gzipped file diffs blob SHA-256 for cross-device & offline diff review

	LastSyncedAt    *time.Time      `json:"lastSyncedAt,omitempty"`
	CompletedAt     *time.Time      `json:"completedAt,omitempty"`
	CreatedAt       time.Time       `json:"createdAt"`
	UpdatedAt       time.Time       `json:"updatedAt"`
}

// StationOverride allows user manual overrides & default runtime params that auto-detection never clobbers (§4.1).
type StationOverride struct {
	StationID      StationID      `json:"stationId"`
	CustomPath     string         `json:"customPath,omitempty"`
	CustomArgs     string         `json:"customArgs,omitempty"`
	CustomPort     int            `json:"customPort,omitempty"`
	DefaultModel    string         `json:"defaultModel,omitempty"`
	DefaultEffort   string         `json:"defaultEffort,omitempty"`   // "" | low | medium | high | xhigh | max
	DefaultMode     PermissionMode `json:"defaultMode,omitempty"`     // "" | autonomous_local | editable | readonly
	DefaultSandbox  string         `json:"defaultSandbox,omitempty"`  // "" | on | off
	DefaultSubAgent string         `json:"defaultSubAgent,omitempty"` // default internal sub-agent/provider id for Orca (claude|antigravity|codex|cursor) or T3 Code (claudeAgent|antigravity|codex|magpie)
	LaunchMode      string         `json:"launchMode,omitempty"`      // codex: cli|desktop; cursor: headless|acp; deepseek_harness: acp|headless|custom
	Profile        string         `json:"profile,omitempty"`        // deepseek_harness custom profile name
	BaseURL        string         `json:"baseUrl,omitempty"`        // optional API base URL override
	APIKey         string         `json:"apiKey,omitempty"`         // optional API key override (masked on snapshot)
	HasAPIKey      bool           `json:"hasApiKey,omitempty"`
	HiddenInDock   bool           `json:"hiddenInDock,omitempty"`
	Enabled        bool           `json:"enabled"`
}

// MCPServerConfig defines a reusable MCP server managed in StarHelm's MCP library.
type MCPServerConfig struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Transport  string            `json:"transport"` // "stdio" | "http"
	Command    string            `json:"command,omitempty"`
	Args       []string          `json:"args,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	HasEnv     bool              `json:"hasEnv,omitempty"`
	URL        string            `json:"url,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	HasHeaders bool              `json:"hasHeaders,omitempty"`
	Enabled    bool              `json:"enabled"`
	SourceHint string            `json:"sourceHint,omitempty"` // manual | claude | codex | agy | cursor
}

// DiscoveredMCPServer is a read-only preview of a locally configured MCP server that can be imported into StarHelm.
type DiscoveredMCPServer struct {
	SourceKey       string   `json:"sourceKey"`
	Name            string   `json:"name"`
	Transport       string   `json:"transport"` // "stdio" | "http"
	Command         string   `json:"command,omitempty"`
	Args            []string `json:"args,omitempty"`
	URL             string   `json:"url,omitempty"`
	HasEnv          bool     `json:"hasEnv,omitempty"`
	HasHeaders      bool     `json:"hasHeaders,omitempty"`
	SourceHint      string   `json:"sourceHint"` // claude | codex | agy | cursor
	SourceFile      string   `json:"sourceFile,omitempty"`
	AlreadyImported bool     `json:"alreadyImported,omitempty"`
}

// CustomAgentConfig defines a user-created LLM agent station with toggleable built-in tools and MCP mounting.
type CustomAgentConfig struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	Role         string         `json:"role,omitempty"`
	Protocol     string         `json:"protocol"` // "openai" | "anthropic"
	BaseURL      string         `json:"baseUrl"`
	APIKey       string         `json:"apiKey,omitempty"`
	HasAPIKey    bool           `json:"hasApiKey,omitempty"`
	Model        string         `json:"model"`
	SystemPrompt string         `json:"systemPrompt,omitempty"`
	Temperature  *float64       `json:"temperature,omitempty"`
	MaxTokens    int            `json:"maxTokens,omitempty"`
	MaxToolTurns int            `json:"maxToolTurns,omitempty"`
	ToolsEnabled bool           `json:"toolsEnabled"`
	EnabledTools []string       `json:"enabledTools,omitempty"`
	MCPServerIDs []string       `json:"mcpServerIds,omitempty"`
	DefaultMode  PermissionMode `json:"defaultMode,omitempty"` // autonomous_local | editable | readonly
	Enabled      bool           `json:"enabled"`
	ShowInDock   bool           `json:"showInDock"`
	AccentColor  string         `json:"accentColor,omitempty"`
}

// SubAgentOption describes one selectable internal agent/provider exposed by a host station
// such as Orca (claude, antigravity, codex, cursor) or T3 Code (claudeAgent, antigravity, codex, custom provider instances).
type SubAgentOption struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Driver          string   `json:"driver,omitempty"`
	Default         bool     `json:"default,omitempty"`
	DefaultModel    string   `json:"defaultModel,omitempty"`
	AvailableModels []string `json:"availableModels,omitempty"`
}

// StationProbe reports live detected status of an agent engine (§4.1 / J1-J2).
type StationProbe struct {
	ID                   StationID        `json:"id"`
	Name                 string           `json:"name"`
	Role                 string           `json:"role"`
	Ready                bool             `json:"ready"`
	Version              string           `json:"ver"`
	DetectedPath         string           `json:"detectedPath,omitempty"`
	EffectivePath        string           `json:"effectivePath,omitempty"`
	Overridden           bool             `json:"overridden"`
	AvailableModels      []string         `json:"availableModels,omitempty"`
	SubAgents            []SubAgentOption `json:"subAgents,omitempty"`
	Reason               string    `json:"reason,omitempty"`
	FixHint              string    `json:"fixHint,omitempty"`
	SupportsDetach       bool      `json:"supportsDetach"`
	SupportsResume       bool      `json:"supportsResume"`
	SupportsNativePrompt bool      `json:"supportsNativePrompt"`
	SupportsHardDeny     bool      `json:"supportsHardDeny"`
	CapabilityNote       string    `json:"capabilityNote,omitempty"`
	LatestVersion        string    `json:"latestVer,omitempty"`
	HasUpdate            bool      `json:"hasUpdate,omitempty"`
	UpdateChecked        bool      `json:"updateChecked,omitempty"`
	DownloadURL          string    `json:"downloadUrl,omitempty"`
	CanAutoInstall       bool      `json:"canAutoInstall,omitempty"`
	CanAutoUpdate        bool      `json:"canAutoUpdate,omitempty"`
	IsCustom             bool      `json:"isCustom,omitempty"`
	ShowInDock           bool      `json:"showInDock"`
	LaunchMode           string    `json:"launchMode,omitempty"`
	SupportsNativePTY    bool      `json:"supportsNativePty,omitempty"`
	SupportedModes       []string  `json:"supportedModes,omitempty"`
	DesktopReady         bool      `json:"desktopReady,omitempty"`
	DesktopPath          string    `json:"desktopPath,omitempty"`
	Protocol             string    `json:"protocol,omitempty"`
	CheckedAt            time.Time `json:"checkedAt"`
}

// SourceStatus reports live sync health of Dida365, Yunxiao, or DingTalk-T3 pipeline.
type SourceStatus struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Ready         bool       `json:"ready"`
	Unconfigured  bool       `json:"unconfigured,omitempty"`
	RateLimited   bool       `json:"rateLimited,omitempty"`
	RetryAfterAt  *time.Time `json:"retryAfterAt,omitempty"`
	Endpoint      string     `json:"endpoint,omitempty"`
	Reason        string     `json:"reason,omitempty"`
	LastSuccessAt *time.Time `json:"lastSuccessAt,omitempty"`
	LastError     string     `json:"lastError,omitempty"`
	ItemCount     int        `json:"itemCount"`
	Detail        string     `json:"detail,omitempty"`
}

// DingTalkJobHealth reflects the 2 read-only T3 Code scheduled tasks (§1.2 / §4.1).
type DingTalkJobHealth struct {
	TaskID        string `json:"taskId"`
	Title         string `json:"title"`
	Enabled       bool   `json:"enabled"`
	LastRunAt     string `json:"lastRunAt"`
	LastRunStatus string `json:"lastRunStatus"`
	LastRunError  string `json:"lastRunError,omitempty"`
	RunCount      int    `json:"runCount"`
}

// RepoEntry represents a configured local code repository for fast dispatch recommendation (§4.3).
type RepoEntry struct {
	Name             string `json:"name"`
	Path             string `json:"path"`
	IsGit            bool   `json:"isGit"`
	Default          bool   `json:"default,omitempty"`
	Description      string `json:"description,omitempty"`      // Repo purpose/module ownership for AI split grounding
	ExcludeFromSplit bool   `json:"excludeFromSplit,omitempty"` // Exclude legacy/archived repos from AI split auto-discovery & inspection
}

// AppSettings persists all appearance, desktop, sync, concurrency, DND & isolation preferences (§5).
type AppSettings struct {
	// Appearance (§5.2–§5.4)
	ThemeID       string `json:"themeId"`
	ColorMode     string `json:"colorMode"` // dark | light | system
	CustomAccent  string `json:"customAccent,omitempty"`
	FontPreset    string `json:"fontPreset,omitempty"`   // modern | yahei | serif | mono
	FontUI        string `json:"fontUI,omitempty"`       // Custom UI chrome font family (empty = follow preset)
	FontProse     string `json:"fontProse,omitempty"`    // Custom Markdown / document prose font family
	FontTerminal  string `json:"fontTerminal,omitempty"` // Custom live terminal prose font family
	FontCode      string `json:"fontCode,omitempty"`     // Custom code block / inline code / log font family
	FontScale     int    `json:"fontScale,omitempty"`    // 92 | 100 | 108 | 116
	GlassEnabled  bool   `json:"glassEnabled"`
	GlassOpacity  int    `json:"glassOpacity"` // 0..100
	BlurStrength  string `json:"blurStrength"` // off | soft | standard | rich
	MotionLevel   string `json:"motionLevel"`  // full | reduced | off

	// Desktop & Tray (§5.1)
	AutostartEnabled   bool `json:"autostartEnabled"`
	AutostartSilent    bool `json:"autostartSilent"`
	AutostartInitDone  bool `json:"autostartInitDone"`
	CloseToTray        bool `json:"closeToTray"`
	MinimizeToTray     bool `json:"minimizeToTray"`

	// Scheduling, Safety & Notifications (§4.2–§4.9)
	MaxConcurrency       int             `json:"maxConcurrency"`
	SplitMaxConcurrency  int             `json:"splitMaxConcurrency"`  // Concurrent AI split jobs (1..12, default 3)
	SplitAmbiguityPolicy string          `json:"splitAmbiguityPolicy"` // "draft_with_warning" (default) | "clarify_first"
	SyncIntervalMin      int             `json:"syncIntervalMin"`
	IncomingToastSec   int             `json:"incomingToastSec"` // default 5s, 0=manual close
	SoundEnabled       bool            `json:"soundEnabled"`     // master sound notification switch
	SoundVolume        int             `json:"soundVolume"`      // 0..100, default 80
	SoundIncoming      string          `json:"soundIncoming"`    // duang | pop | chime | bell | radar | success | alert | system | none
	SoundCompleted     string          `json:"soundCompleted"`   // success | chime | bell | pop | radar | alert | system | none
	SoundAttention     string          `json:"soundAttention"`   // alert | chime | bell | pop | radar | success | system | none
	DNDEnabled         bool            `json:"dndEnabled"`
	DNDStart           string          `json:"dndStart"` // "22:00"
	DNDEnd             string          `json:"dndEnd"`   // "08:00"
	IsolationPolicy    IsolationPolicy `json:"isolationPolicy"`
	RetentionDays      int             `json:"retentionDays"`
	AutoArchiveDays    int             `json:"autoArchiveDays"` // >0: auto-archive finished history after N days (default 14); -1: disabled

	// Source Filters & Complete Dida365 / Yunxiao / DingTalk Configs (§4.1–§4.2)
	DidaIncludeLists     []string `json:"didaIncludeLists"`
	ExcludedDidaLists    []string `json:"excludedDidaLists"`
	DidaIncludeInbox     bool     `json:"didaIncludeInbox"`
	DidaKinds            []string `json:"didaKinds"`           // TEXT | CHECKLIST | NOTE
	DidaPriorities       []int    `json:"didaPriorities"`      // 0, 1, 3, 5 (empty = all)
	DidaTags             []string `json:"didaTags"`            // tag filter (empty = all)
	DidaTimeRange        string   `json:"didaTimeRange"`       // all | today | 7d | 14d | 30d | 90d | custom
	DidaStartDate        string   `json:"didaStartDate,omitempty"`
	DidaEndDate          string   `json:"didaEndDate,omitempty"`
	DidaStatuses         []string `json:"didaStatuses"`        // undone | completed | abandoned
	DidaSyncIntervalSec  int      `json:"didaSyncIntervalSec"` // 15=real-time, 30, 60, 300, 900, 0=manual
	DidaTwoWaySync       bool     `json:"didaTwoWaySync"`

	IncludedYXProjects     []string `json:"includedYunxiaoProjects"`
	YunxiaoCategories      []string `json:"yunxiaoCategories"`      // Req | Task | Bug
	YunxiaoScope           string   `json:"yunxiaoScope"`           // assigned_self | created_self | both | all
	YunxiaoPriorities      []string `json:"yunxiaoPriorities"`      // priority IDs/names
	YunxiaoTimeRange       string   `json:"yunxiaoTimeRange"`       // all | 7d | 30d | 90d | custom
	YunxiaoStartDate       string   `json:"yunxiaoStartDate,omitempty"`
	YunxiaoEndDate         string   `json:"yunxiaoEndDate,omitempty"`
	YunxiaoStatusScope      string   `json:"yunxiaoStatusScope"`                // open | all | custom
	YunxiaoSelectedStatuses []string `json:"yunxiaoSelectedStatuses,omitempty"` // Multi-select Yunxiao workflow status names/IDs
	YunxiaoCustomStatus     string   `json:"yunxiaoCustomStatus,omitempty"`
	YunxiaoPerPage         int      `json:"yunxiaoPerPage"`
	YunxiaoOrderBy         string   `json:"yunxiaoOrderBy"`         // gmtCreate | gmtModified | priority | status
	YunxiaoSyncIntervalSec int                         `json:"yunxiaoSyncIntervalSec"` // 15=real-time, 30, 60, 300, 900, 0=manual
	YunxiaoTwoWaySync      bool                        `json:"yunxiaoTwoWaySync"`
	SplitRoles             []SplitRoleConfig            `json:"splitRoles,omitempty"`         // customizable AI split roles / tracks
	SplitMemberProfiles    []SplitMemberProfile         `json:"splitMemberProfiles,omitempty"` // per-member ownership descriptions for multi-person role assignment
	SplitRoleAssignees     map[string]SplitRoleAssignee `json:"splitRoleAssignees,omitempty"` // role -> default Yunxiao assignee
	SplitGlobalRules       string                       `json:"splitGlobalRules,omitempty"`   // global team architecture & split boundary rules
	SplitProjectRules      map[string]string            `json:"splitProjectRules,omitempty"`  // projectKey (ID or Name) -> per-project split boundary rules

	DidaEndpoint         string                        `json:"didaEndpoint,omitempty"`
	DidaAuthMode         string                        `json:"didaAuthMode,omitempty"` // oauth | token | local_mcp
	DidaToken            string                        `json:"didaToken,omitempty"`
	DidaRefreshToken     string                        `json:"didaRefreshToken,omitempty"`
	DidaTokenExpiresAt   string                        `json:"didaTokenExpiresAt,omitempty"`
	DidaMCPHeaders       string                        `json:"didaMcpHeaders,omitempty"`
	HasDidaMCPHeaders    bool                          `json:"hasDidaMcpHeaders,omitempty"`
	HasDidaToken         bool                          `json:"hasDidaToken,omitempty"`
	YunxiaoEndpoint      string                        `json:"yunxiaoEndpoint,omitempty"`
	YunxiaoToken         string                        `json:"yunxiaoToken,omitempty"`
	HasYunxiaoToken      bool                          `json:"hasYunxiaoToken,omitempty"`
	YunxiaoOrgID         string                        `json:"yunxiaoOrgId,omitempty"`
	DingTalkMode           string                        `json:"dingTalkMode,omitempty"` // native_dws | t3_dida | mcp
	DingTalkActiveDays     []int                         `json:"dingTalkActiveDays,omitempty"`     // 1=Mon..7=Sun
	DingTalkStartTime      string                        `json:"dingTalkStartTime,omitempty"`      // "00:00" (00:00-24:00 = all day)
	DingTalkEndTime        string                        `json:"dingTalkEndTime,omitempty"`        // "24:00" (00:00-24:00 = all day)
	DingTalkAtMeAlways     bool                          `json:"dingTalkAtMeAlways"`               // allow @me 24/7 outside active schedule
	DingTalkAgentStation   string                        `json:"dingTalkAgentStation,omitempty"`   // "" (auto) | claude | codex | agy | api
	DingTalkWatchDirect      bool                          `json:"dingTalkWatchDirect"`              // monitor direct messages
	DingTalkWatchGroup       bool                          `json:"dingTalkWatchGroup"`               // monitor active/watch groups
	DingTalkWatchSelfReply   bool                          `json:"dingTalkWatchSelfReply"`           // monitor own replies 24/7 for progress/closure
	DingTalkBlockAtMeIgnored bool                          `json:"dingTalkBlockAtMeIgnored"`         // block @me inside ignored groups/senders
	DingTalkAtMeDebounceSec  int                           `json:"dingTalkAtMeDebounceSec"`          // burst debounce for @me & self-reply (default 3s)
	DingTalkMsgDebounceSec   int                           `json:"dingTalkMsgDebounceSec"`           // burst debounce for direct & group msgs (default 8s)
	DingTalkFallbackMin      int                           `json:"dingTalkFallbackMin"`              // fallback poll interval in minutes (0=off, default 5)
	DingTalkCatchupEnabled   bool                          `json:"dingTalkCatchupEnabled"`           // whether to catch up missed todos while StarHelm was not running (default true)
	DingTalkCatchupMaxHours  int                           `json:"dingTalkCatchupMaxHours"`          // max offline catch-up lookback in hours (default 24, range 1..720)
	DingTalkCatchupUnit      string                        `json:"dingTalkCatchupUnit,omitempty"`    // UI display unit: "hour" | "day" (default "hour")
	DingTalkSyncToDida       bool                          `json:"dingTalkSyncToDida"`               // optionally mirror new DingTalk todos to Dida365
	DingTalkWatchGroups      []string                      `json:"dingTalkWatchGroups,omitempty"`    // focus groups watched even without @me
	DingTalkIgnoreGroups     []string                      `json:"dingTalkIgnoreGroups,omitempty"`   // ignored group names
	DingTalkIgnoreUsers      []string                      `json:"dingTalkIgnoreUsers,omitempty"`    // ignored sender names
	DingTalkIgnoreKeywords   []string                      `json:"dingTalkIgnoreKeywords,omitempty"` // ignored sender/group keywords
	DingTalkSelfAliases             []string                      `json:"dingTalkSelfAliases,omitempty"`     // user names/aliases for self-reply & triage
	DingTalkSelfOpenID              string                        `json:"dingTalkSelfOpenId,omitempty"`      // optional openDingTalkId for exact self detection
	DingTalkVoiceLearnEnabled       bool                          `json:"dingTalkVoiceLearnEnabled"`         // periodically learn user's personal DingTalk speaking style
	DingTalkVoiceLearnIntervalHours int                           `json:"dingTalkVoiceLearnIntervalHours"`   // auto-learn cadence in hours (default 24; 0 = manual only)
	T3DBPath               string                        `json:"t3DbPath,omitempty"`
	DingTalkMCPEndpoint  string                        `json:"dingTalkMcpEndpoint,omitempty"`
	DingTalkToken        string                        `json:"dingTalkToken,omitempty"`
	HasDingTalkToken     bool                          `json:"hasDingTalkToken,omitempty"`
	DingTalkAppKey       string                        `json:"dingTalkAppKey,omitempty"`
	DingTalkAppSecret    string                        `json:"dingTalkAppSecret,omitempty"`
	HasDingTalkAppSecret bool                          `json:"hasDingTalkAppSecret,omitempty"`
	DWSPath              string                        `json:"dwsPath,omitempty"`
	PolishAgentStation   string                        `json:"polishAgentStation,omitempty"` // "" (auto/follow DingTalkAgentStation) | any StationID | api
	PolishBaseURL        string                        `json:"polishBaseUrl,omitempty"`
	PolishAPIKey         string                        `json:"polishApiKey,omitempty"`
	HasPolishAPIKey      bool                          `json:"hasPolishApiKey,omitempty"`
	PolishModel          string                        `json:"polishModel,omitempty"`
	DefaultWorkspace     string                        `json:"defaultWorkspace,omitempty"` // default repo/workspace dir (or "__noncode__" or "" for auto)
	PromptTemplates      []PromptTemplate              `json:"promptTemplates,omitempty"`
	Repos                []RepoEntry                   `json:"repos"`
	StationOverrides     map[StationID]StationOverride `json:"stationOverrides"`
	CustomAgents           []CustomAgentConfig           `json:"customAgents,omitempty"`
	MCPServers             []MCPServerConfig             `json:"mcpServers,omitempty"`
	AutoCrossReviewDefault bool                          `json:"autoCrossReviewDefault"`
	QuickCaptureHotkey     string                        `json:"quickCaptureHotkey,omitempty"` // default "Alt+Shift+N"
	Shortcuts              map[string]string             `json:"shortcuts,omitempty"`          // customizable in-app keyboard shortcuts

	// Role Profile, Capability Flags, Onboarding & Zero-Dependency Cloud AI Assistant
	RoleProfile         RoleProfile          `json:"roleProfile,omitempty"` // dev | qa | pm | ops | custom
	Features            *FeatureFlags        `json:"features,omitempty"`
	DefaultStreamView   string               `json:"defaultStreamView,omitempty"` // auto | term | steps | raw
	DidaFeatureMigrated bool                 `json:"didaFeatureMigrated,omitempty"`
	CodeReview          *CodeReviewConfig    `json:"codeReview,omitempty"`
	Connect             *ConnectConfig       `json:"connect,omitempty"`
	Sync                    *SyncConfig          `json:"sync,omitempty"`
	SyncMemberAliases       map[string]string    `json:"syncMemberAliases,omitempty"`
	SyncPreferredExecHostID string               `json:"syncPreferredExecHostId,omitempty"`
	SyncExecMode            string               `json:"syncExecMode,omitempty"`
	SyncExecHostOrder       []string             `json:"syncExecHostOrder,omitempty"`
	DesktopWidget           *DesktopWidgetConfig `json:"desktopWidget,omitempty"`
	OnboardingCompleted bool                 `json:"onboardingCompleted"`
	CloudAIProtocol     string        `json:"cloudAiProtocol,omitempty"` // openai | anthropic
	CloudAIBaseURL      string        `json:"cloudAiBaseUrl,omitempty"`
	CloudAIAPIKey       string        `json:"cloudAiApiKey,omitempty"`
	HasCloudAIAPIKey    bool          `json:"hasCloudAiApiKey,omitempty"`
	CloudAIModel        string        `json:"cloudAiModel,omitempty"`
	CloudAISystemPrompt string        `json:"cloudAiSystemPrompt,omitempty"`
}

// Sync execution policy modes shared across all desktops and mobile via LWW CRDT.
const (
	SyncExecModeAuto       = "auto"
	SyncExecModeOrdered    = "ordered"
	SyncExecModeRoundRobin = "round_robin"
	SyncExecModeRandom     = "random"
	SyncExecModeLeastBusy  = "least_busy"
)

// ParseSyncExecMode validates and canonicalizes a sync execution policy mode.
// Empty string is accepted as SyncExecModeAuto; unrecognized values return (SyncExecModeAuto, false).
func ParseSyncExecMode(mode string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", SyncExecModeAuto:
		return SyncExecModeAuto, true
	case SyncExecModeOrdered:
		return SyncExecModeOrdered, true
	case SyncExecModeRoundRobin:
		return SyncExecModeRoundRobin, true
	case SyncExecModeRandom:
		return SyncExecModeRandom, true
	case SyncExecModeLeastBusy:
		return SyncExecModeLeastBusy, true
	default:
		return SyncExecModeAuto, false
	}
}

// NormalizeSyncExecMode returns the canonical sync execution policy mode, defaulting empty or unknown values to SyncExecModeAuto.
func NormalizeSyncExecMode(mode string) string {
	canon, _ := ParseSyncExecMode(mode)
	return canon
}

// DesktopWidgetConfig persists preferences and screen bounds for StarHelm's native desktop sticky widget.
type DesktopWidgetConfig struct {
	Enabled            bool   `json:"enabled"`
	PinMode            string `json:"pinMode,omitempty"`      // desktop | topmost | normal (default: desktop)
	Locked             bool   `json:"locked"`
	Opacity            int    `json:"opacity"`                // 55..100 (default: 90)
	View               string `json:"view,omitempty"`         // today | tomorrow | week | all (default: today)
	StatusFilter       string `json:"statusFilter,omitempty"` // all | inbox | queued | running | needs_me | paused | review | failed | shelved | done
	Mode               string `json:"mode,omitempty"`         // list | calendar (default: list)
	FontSize           string `json:"fontSize,omitempty"`     // sm | md | lg | xl (also accepts legacy small | medium | large | xlarge; default: md)
	ThemeMode          string `json:"themeMode,omitempty"`    // auto | dark | light (also accepts legacy system; default: auto)
	DrawerWidth        int    `json:"drawerWidth,omitempty"`  // 280..720 (default: 380)
	ShowCompleted      bool   `json:"showCompleted"`
	X                  int    `json:"x"`
	Y                  int    `json:"y"`
	Width              int    `json:"width"`
	Height             int    `json:"height"`
	HasBounds          bool   `json:"hasBounds,omitempty"`
	CreateX            int    `json:"createX,omitempty"`
	CreateY            int    `json:"createY,omitempty"`
	CreateWidth        int    `json:"createWidth,omitempty"`
	CreateHeight       int    `json:"createHeight,omitempty"`
	HasCreateBounds    bool   `json:"hasCreateBounds,omitempty"`
	DispatchX          int    `json:"dispatchX,omitempty"`
	DispatchY          int    `json:"dispatchY,omitempty"`
	DispatchWidth      int    `json:"dispatchWidth,omitempty"`
	DispatchHeight     int    `json:"dispatchHeight,omitempty"`
	HasDispatchBounds  bool   `json:"hasDispatchBounds,omitempty"`
	DueReminderEnabled bool   `json:"dueReminderEnabled"`
}

// NormalizeDesktopWidgetConfig fills sane defaults and clamps bounds/opacity.
func NormalizeDesktopWidgetConfig(in *DesktopWidgetConfig) DesktopWidgetConfig {
	if in == nil {
		return DesktopWidgetConfig{
			Enabled:            false,
			PinMode:            "desktop",
			Locked:             false,
			Opacity:            90,
			View:               "today",
			StatusFilter:       "all",
			Mode:               "list",
			FontSize:           "md",
			ThemeMode:          "auto",
			DrawerWidth:        380,
			ShowCompleted:      false,
			Width:              380,
			Height:             620,
			DueReminderEnabled: true,
		}
	}
	out := *in
	switch strings.ToLower(strings.TrimSpace(out.PinMode)) {
	case "desktop", "topmost", "normal":
		out.PinMode = strings.ToLower(strings.TrimSpace(out.PinMode))
	default:
		out.PinMode = "desktop"
	}
	if out.Opacity < 55 || out.Opacity > 100 {
		if out.Opacity == 0 {
			out.Opacity = 90
		} else if out.Opacity < 55 {
			out.Opacity = 55
		} else {
			out.Opacity = 100
		}
	}
	switch strings.ToLower(strings.TrimSpace(out.View)) {
	case "today", "tomorrow", "week", "all", "overdue", "inbox", "review":
		out.View = strings.ToLower(strings.TrimSpace(out.View))
	default:
		out.View = "today"
	}
	switch strings.ToLower(strings.TrimSpace(out.StatusFilter)) {
	case "all", "inbox", "running", "review", "shelved", "done", "other", "queued", "needs_me", "paused", "failed":
		out.StatusFilter = strings.ToLower(strings.TrimSpace(out.StatusFilter))
	default:
		out.StatusFilter = "all"
	}
	switch strings.ToLower(strings.TrimSpace(out.Mode)) {
	case "list", "calendar":
		out.Mode = strings.ToLower(strings.TrimSpace(out.Mode))
	default:
		out.Mode = "list"
	}
	switch strings.ToLower(strings.TrimSpace(out.FontSize)) {
	case "sm", "small":
		out.FontSize = "sm"
	case "md", "medium":
		out.FontSize = "md"
	case "lg", "large":
		out.FontSize = "lg"
	case "xl", "xlarge":
		out.FontSize = "xl"
	default:
		out.FontSize = "md"
	}
	switch strings.ToLower(strings.TrimSpace(out.ThemeMode)) {
	case "dark", "light":
		out.ThemeMode = strings.ToLower(strings.TrimSpace(out.ThemeMode))
	case "auto", "system":
		out.ThemeMode = "auto"
	default:
		out.ThemeMode = "auto"
	}
	if out.DrawerWidth < 280 {
		out.DrawerWidth = 380
	} else if out.DrawerWidth > 960 {
		out.DrawerWidth = 960
	}
	if out.Width < 300 {
		out.Width = 380
	} else if out.Width > 2400 {
		out.Width = 2400
	}
	if out.Height < 320 {
		out.Height = 620
	} else if out.Height > 1800 {
		out.Height = 1800
	}
	if out.CreateWidth > 0 {
		if out.CreateWidth < 480 {
			out.CreateWidth = 480
		} else if out.CreateWidth > 2200 {
			out.CreateWidth = 2200
		}
	}
	if out.CreateHeight > 0 {
		if out.CreateHeight < 420 {
			out.CreateHeight = 420
		} else if out.CreateHeight > 1600 {
			out.CreateHeight = 1600
		}
	}
	if out.DispatchWidth > 0 {
		if out.DispatchWidth < 560 {
			out.DispatchWidth = 560
		} else if out.DispatchWidth > 2400 {
			out.DispatchWidth = 2400
		}
	}
	if out.DispatchHeight > 0 {
		if out.DispatchHeight < 460 {
			out.DispatchHeight = 460
		} else if out.DispatchHeight > 1600 {
			out.DispatchHeight = 1600
		}
	}
	return out
}

// PromptTemplate is a reusable user-defined dispatch/command prompt snippet.
type PromptTemplate struct {
	Label    string `json:"label"`
	Slash    string `json:"slash,omitempty"`
	Category string `json:"category,omitempty"`
	Pinned   bool   `json:"pinned,omitempty"`
	Text     string `json:"text"`
}

// DefaultSettings returns the requirements-compliant initial configuration.
func DefaultSettings() AppSettings {
	return AppSettings{
		ThemeID:                "carbon-slate",
		ColorMode:              "dark",
		FontPreset:             "modern",
		FontScale:              100,
		GlassEnabled:           true,
		GlassOpacity:           72,
		BlurStrength:           "standard",
		MotionLevel:            "full",
		AutostartEnabled:       false,
		AutostartSilent:        true,
		CloseToTray:            true,
		MinimizeToTray:         false,
		MaxConcurrency:         4,
		SplitMaxConcurrency:    3,
		SplitAmbiguityPolicy:   "draft_with_warning",
		SyncIntervalMin:        5,
		IncomingToastSec:       5,
		SoundEnabled:           true,
		SoundVolume:            80,
		SoundIncoming:          "duang",
		SoundCompleted:         "success",
		SoundAttention:         "alert",
		DNDEnabled:             true,
		DNDStart:               "22:00",
		DNDEnd:                 "08:00",
		IsolationPolicy:        IsolationHardDeny,
		RetentionDays:          30,
		AutoArchiveDays:        14,
		QuickCaptureHotkey:     "Alt+Shift+N",
		DidaIncludeLists:       []string{},
		ExcludedDidaLists:      []string{},
		DidaIncludeInbox:       true,
		DidaKinds:              []string{"TEXT", "CHECKLIST", "NOTE"},
		DidaPriorities:         []int{},
		DidaTags:               []string{},
		DidaTimeRange:          "all",
		DidaStatuses:           []string{"undone"},
		DidaSyncIntervalSec:    60,
		DidaTwoWaySync:         true,
		IncludedYXProjects:     []string{},
		YunxiaoCategories:      []string{"Req", "Task", "Bug"},
		YunxiaoScope:           "assigned_self",
		YunxiaoPriorities:      []string{},
		YunxiaoTimeRange:       "all",
		YunxiaoStatusScope:     "open",
		YunxiaoPerPage:         100,
		YunxiaoOrderBy:         "gmtCreate",
		YunxiaoSyncIntervalSec: 300,
		YunxiaoTwoWaySync:      true,
		DidaEndpoint:           "https://mcp.dida365.com",
		DidaAuthMode:           "oauth",
		YunxiaoEndpoint:        "",
		DingTalkMode:           "native_dws",
		DingTalkActiveDays:     []int{1, 2, 3, 4, 5},
		DingTalkStartTime:      "00:00",
		DingTalkEndTime:        "24:00",
		DingTalkAtMeAlways:     true,
		DingTalkAgentStation:   "",
		DingTalkWatchDirect:      true,
		DingTalkWatchGroup:       true,
		DingTalkWatchSelfReply:   true,
		DingTalkBlockAtMeIgnored: false,
		DingTalkAtMeDebounceSec:  3,
		DingTalkMsgDebounceSec:   8,
		DingTalkFallbackMin:      5,
		DingTalkCatchupEnabled:   true,
		DingTalkCatchupMaxHours:  24,
		DingTalkCatchupUnit:      "hour",
		DingTalkSyncToDida:       false,
		DingTalkWatchGroups:      []string{},
		DingTalkIgnoreGroups:     []string{},
		DingTalkIgnoreUsers:      []string{},
		DingTalkIgnoreKeywords:   []string{"告警", "监控", "通知", "机器人", "助手", "审批", "应用中心", "播报", "推送"},
		DingTalkSelfAliases:             []string{},
		DingTalkSelfOpenID:              "",
		DingTalkVoiceLearnEnabled:       true,
		DingTalkVoiceLearnIntervalHours: 24,
		StationOverrides:       map[StationID]StationOverride{},
		CustomAgents:           []CustomAgentConfig{},
		MCPServers:             []MCPServerConfig{},
		Repos:                  []RepoEntry{},
		DesktopWidget: &DesktopWidgetConfig{
			Enabled:            false,
			PinMode:            "desktop",
			Locked:             false,
			Opacity:            90,
			View:               "today",
			ShowCompleted:      false,
			Width:              380,
			Height:             620,
			DueReminderEnabled: true,
		},
	}
}

// DingTalkIntakeLog records one recent message evaluated by StarHelm's native DingTalk AI agent.
type DingTalkIntakeLog struct {
	Time    string `json:"time"`
	Channel string `json:"channel"`
	Sender  string `json:"sender"`
	Action  string `json:"action"` // create | progress | complete | skip | error
	Summary string `json:"summary"`
	Engine  string `json:"engine,omitempty"`
}

// DingTalkHealthIssue describes a blocking or degraded DingTalk intake condition with direct fix target.
type DingTalkHealthIssue struct {
	Code        string `json:"code"`                  // dws_missing | dws_auth | no_ai_engine | listener_error | missing_self_alias
	Severity    string `json:"severity"`              // error | warn
	Title       string `json:"title"`
	Detail      string `json:"detail"`
	ActionTab   string `json:"actionTab"`             // dingtalk | stations | profile
	ActionFocus string `json:"actionFocus,omitempty"` // target element id inside settings to scroll & highlight
	ActionLabel string `json:"actionLabel,omitempty"`
}

// DingTalkRuntimeStatus reports live state of StarHelm's built-in DingTalk listener & agent triage worker.
type DingTalkRuntimeStatus struct {
	Mode                 string                `json:"mode"`
	Running              bool                  `json:"running"`
	InActiveTime         bool                  `json:"inActiveTime"`
	ScheduleText         string                `json:"scheduleText"`
	AgentEngine          string                `json:"agentEngine,omitempty"`
	LastSyncAt           string                `json:"lastSyncAt,omitempty"`
	LastError            string                `json:"lastError,omitempty"`
	HandledCount         int                   `json:"handledCount"`
	CreatedCount         int                   `json:"createdCount"`
	EffectiveSelfAliases []string              `json:"effectiveSelfAliases,omitempty"`
	Issues               []DingTalkHealthIssue `json:"issues,omitempty"`
	Logs                 []DingTalkIntakeLog   `json:"logs,omitempty"`
}

// DesktopPrivilegeNotice warns when StarHelm runs at a lower Windows integrity level than explorer.exe or the default browser
// (causing Windows UIPI to silently block system tray registration and browser link handoff).
type DesktopPrivilegeNotice struct {
	Code         string `json:"code"`         // uipi_lower_than_desktop | uipi_lower_than_browser
	Title        string `json:"title"`
	Detail       string `json:"detail"`
	SelfLevel    string `json:"selfLevel"`    // low | medium | high
	DesktopLevel string `json:"desktopLevel"` // medium | high
	BrowserName  string `json:"browserName,omitempty"`
	CanRelaunch  bool   `json:"canRelaunch"`
}

// Snapshot is the complete state pushed to the UI on boot or refresh.
type Snapshot struct {
	Tasks             []Task                  `json:"tasks"`
	Stations          []StationProbe          `json:"stations"`
	Sources           []SourceStatus          `json:"sources"`
	DingTalkJobs         []DingTalkJobHealth     `json:"dingTalkJobs"`
	DingTalkRuntime      *DingTalkRuntimeStatus  `json:"dingTalkRuntime,omitempty"`
	DingTalkVoiceProfile *DingTalkVoiceProfile   `json:"dingTalkVoiceProfile,omitempty"`
	DWSStatus            *DWSStatus              `json:"dwsStatus,omitempty"`
	PrivilegeNotice   *DesktopPrivilegeNotice `json:"privilegeNotice,omitempty"`
	Settings          AppSettings             `json:"settings"`
	UsedSlots         int                     `json:"usedSlots"`
	MaxSlots          int                     `json:"maxSlots"`
	AttentionCnt      int                     `json:"attentionCount"`
	InDND             bool                    `json:"inDnd"`
	RetentionDue      int                     `json:"retentionDue"`
	StartupRecovering bool                    `json:"startupRecovering,omitempty"`
	YunxiaoUserID     string                  `json:"yunxiaoUserId,omitempty"`
	YunxiaoUserName   string                  `json:"yunxiaoUserName,omitempty"`
	CodeReviewStats   *CodeReviewSummaryStats `json:"codeReviewStats,omitempty"`
	ConnectStatus     *ConnectStatus          `json:"connectStatus,omitempty"`
	SyncStatus        *SyncStatus             `json:"syncStatus,omitempty"`
	SplitJobs         []SplitJobSummary       `json:"splitJobs"`
	StateVersion      uint64                  `json:"stateVersion"`
}

// DispatchRequest carries the preflight form data for single or multi-task dispatch.
type DispatchRequest struct {
	TaskIDs        []string       `json:"taskIds"`
	StationID      StationID      `json:"stationId"`
	Strategy        string         `json:"strategy"` // single | merge | split
	RepoPath        string         `json:"repoPath"`
	RepoCanonicalID string         `json:"repoCanonicalId,omitempty"`
	IsCodeTask      bool           `json:"isCodeTask"`
	PermissionMode PermissionMode `json:"mode"`
	Model          string         `json:"model,omitempty"`
	Effort         string         `json:"effort,omitempty"`
	Sandbox        string         `json:"sandbox,omitempty"`
	SubAgent       string         `json:"subAgent,omitempty"`
	ExtraNotes        string         `json:"extraNotes"`
	ReplaceExtraNotes bool           `json:"replaceExtraNotes,omitempty"`
	AttachmentIDs     []string       `json:"attachmentIds,omitempty"`
	DependsOnTaskID   string         `json:"dependsOnTaskId,omitempty"`
	AutoDispatchOnDep bool           `json:"autoDispatchOnDep,omitempty"`
	AutoCrossReview   bool           `json:"autoCrossReview,omitempty"`
	ReferenceTaskIDs  []string       `json:"referenceTaskIds,omitempty"`
	UseWorktree       bool           `json:"useWorktree,omitempty"`
	TargetHostID      string         `json:"targetHostId,omitempty"`
}

// UpdateTaskRunConfigRequest updates a task's live agent parameters (model, reasoning effort, approval mode, sandbox)
// before launch, between turns, or hot-applied immediately on a resumable running session.
type UpdateTaskRunConfigRequest struct {
	TaskID         string         `json:"taskId"`
	Model          string         `json:"model"`
	Effort         string         `json:"effort"`
	PermissionMode PermissionMode `json:"mode"`
	Sandbox        string         `json:"sandbox"`
	ApplyNow       bool           `json:"applyNow"`
}

// QuitPlan describes detachable vs non-detachable active tasks before exiting (§5.1).
type QuitPlan struct {
	ActiveCount     int    `json:"activeCount"`
	DetachableTasks []Task `json:"detachableTasks"`
	BlockingTasks   []Task `json:"blockingTasks"`
}

// DWSStatus reports live availability of DingTalk Workspace CLI (dws) for direct reply delivery.
type DWSStatus struct {
	Ready          bool   `json:"ready"`
	Checking       bool   `json:"checking,omitempty"`
	NeedsAuth      bool   `json:"needsAuth,omitempty"`
	TransientError bool   `json:"transientError,omitempty"`
	Path            string `json:"path,omitempty"`
	Version         string `json:"version,omitempty"`
	LatestVersion   string `json:"latestVersion,omitempty"`
	UpdateAvailable bool   `json:"updateAvailable,omitempty"`
	Authenticated   bool   `json:"authenticated"`
	CorpName       string `json:"corpName,omitempty"`
	UserName       string `json:"userName,omitempty"`
	UserID         string `json:"userId,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// DingTalkMention represents a DingTalk user to @mention in a group message.
type DingTalkMention struct {
	OpenDingTalkID string `json:"openDingTalkId"`
	Name           string `json:"name,omitempty"`
}

// DingTalkReplyAttachment represents a local file or uploaded image/file to send alongside a DingTalk reply.
type DingTalkReplyAttachment struct {
	Name       string `json:"name"`
	Path       string `json:"path,omitempty"`       // local absolute path on desktop
	MimeType   string `json:"mimeType,omitempty"`
	SizeBytes  int64  `json:"sizeBytes,omitempty"`
	IsImage    bool   `json:"isImage,omitempty"`
	DataBase64 string `json:"dataBase64,omitempty"` // base64 file bytes for HTML5 drop/paste or mobile upload
}

// DingTalkReplyRequest sends a confirmed reply via dws or falls back to clipboard + DingTalk launch.
type DingTalkReplyRequest struct {
	TaskID            string                    `json:"taskId"`
	TargetMode        string                    `json:"targetMode"`            // group | dm
	Target            string                    `json:"target"`                // display name (group name or person name)
	TargetID          string                    `json:"targetId,omitempty"`    // openConversationId (group) or openDingTalkId (dm)
	Content           string                    `json:"content"`
	Attachments       []DingTalkReplyAttachment `json:"attachments,omitempty"` // optional files/images sent after text (or standalone)
	AITag             bool                      `json:"aiTag"`
	Quote             bool                      `json:"quote,omitempty"`       // send native DingTalk quote reply when RefMsgID is set
	RefMsgID          string                    `json:"refMsgId,omitempty"`    // original openMessageId to quote
	RefConvID         string                    `json:"refConvId,omitempty"`   // original openConversationId (for same-chat verification)
	RefSenderID       string                    `json:"refSenderId,omitempty"` // original sender openDingTalkId
	Mentions          []DingTalkMention         `json:"mentions,omitempty"`    // group @mentions
	AtAll             bool                      `json:"atAll,omitempty"`       // @所有人 (group only)
	NoDesktopFallback bool                      `json:"noDesktopFallback,omitempty"` // headless/mobile caller: do not touch desktop clipboard or launch PC DingTalk
}

// DingTalkGroupOption represents a selectable DingTalk group chat in the reply modal.
type DingTalkGroupOption struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	MemberCount int    `json:"memberCount,omitempty"`
	LastMsgAt   string `json:"lastMsgAt,omitempty"`
}

// DingTalkPersonOption represents a selectable DingTalk colleague for DM or group @mention.
type DingTalkPersonOption struct {
	OpenDingTalkID string `json:"openDingTalkId"`
	Name           string `json:"name"`
	Nick           string `json:"nick,omitempty"`
	DisplayName    string `json:"displayName"`
	Role           string `json:"role,omitempty"`
	GroupName      string `json:"groupName,omitempty"`
}

// DingTalkTargetSuggestion is a non-intrusive 1-click candidate target chip when no explicit chat was resolved.
type DingTalkTargetSuggestion struct {
	Mode   string `json:"mode"` // group | dm
	ID     string `json:"id,omitempty"`
	Name   string `json:"name"`
	Reason string `json:"reason,omitempty"`
}

// DingTalkQuoteCandidate represents a selectable DingTalk message in the same thread (original or linked follow-up) that can be quoted.
type DingTalkQuoteCandidate struct {
	ID         string `json:"id"`
	ConvID     string `json:"convId,omitempty"`
	MsgID      string `json:"msgId"`
	SenderID   string `json:"senderId,omitempty"`
	SenderName string `json:"senderName,omitempty"`
	Text       string `json:"text,omitempty"`
	OccurredAt string `json:"occurredAt,omitempty"`
	Label      string `json:"label,omitempty"`
	IsDefault  bool   `json:"isDefault,omitempty"`
}

// DingTalkReplyContext provides auto-resolved defaults (group/dm, quote message, default @mentions, latest draft) for a task.
type DingTalkReplyContext struct {
	TaskID          string                 `json:"taskId"`
	SourceMode      string                 `json:"sourceMode"` // group | dm | none
	TargetMode      string                 `json:"targetMode"` // group | dm
	TargetName      string                 `json:"targetName,omitempty"`
	TargetID        string                 `json:"targetId,omitempty"`
	TargetReason    string                 `json:"targetReason,omitempty"`
	CanQuote        bool                   `json:"canQuote"`
	RefConvID       string                 `json:"refConvId,omitempty"`
	RefMsgID        string                 `json:"refMsgId,omitempty"`
	RefSenderID     string                 `json:"refSenderId,omitempty"`
	RefSenderName   string                 `json:"refSenderName,omitempty"`
	RefText         string                 `json:"refText,omitempty"`
	QuoteCandidates []DingTalkQuoteCandidate `json:"quoteCandidates,omitempty"`
	DefaultMention  *DingTalkMention       `json:"defaultMention,omitempty"`
	DefaultMentions []DingTalkMention      `json:"defaultMentions,omitempty"`
	GroupMembers      []DingTalkPersonOption     `json:"groupMembers,omitempty"`
	SuggestedTargets  []DingTalkTargetSuggestion `json:"suggestedTargets,omitempty"`
	SuggestedDraft    string                     `json:"suggestedDraft,omitempty"`
	DraftSource       string                     `json:"draftSource,omitempty"`     // reply_block | latest_turn | summary
	DraftSourceNote   string                     `json:"draftSourceNote,omitempty"` // human-readable hint
	DraftRevision     string                     `json:"draftRevision,omitempty"`   // deterministic hash for stale-draft detection
	LatestAgentText   string                     `json:"latestAgentText,omitempty"`
	SuggestAutoPolish bool                       `json:"suggestAutoPolish,omitempty"`
}

// DingTalkDirectory caches selectable DingTalk groups and colleagues for the reply modal.
type DingTalkDirectory struct {
	Groups []DingTalkGroupOption  `json:"groups"`
	People []DingTalkPersonOption `json:"people"`
}

// DingTalkReplyResult reports how the DingTalk reply was delivered.
type DingTalkReplyResult struct {
	Sent             bool     `json:"sent"`
	Method           string   `json:"method"` // dws_group_reply | dws_dm_reply | dws_group | dws_dm | dws_group_attachment | dws_dm_attachment | fallback_clipboard
	Target           string   `json:"target"`
	Message          string   `json:"message"`
	MessageID        string   `json:"messageId,omitempty"`
	SentAttachments  int      `json:"sentAttachments,omitempty"`
	AttachmentErrors []string `json:"attachmentErrors,omitempty"`
	ClipboardText    string   `json:"clipboardText,omitempty"`
	Raw              string   `json:"raw,omitempty"`
}

// DingTalkVoiceSample stores one sanitized self-authored DingTalk message used to learn the user's personal speaking style.
type DingTalkVoiceSample struct {
	ID        string     `json:"id"`
	Text      string     `json:"text"`
	ConvType  string     `json:"convType,omitempty"` // group | dm
	ConvName  string     `json:"convName,omitempty"`
	Source    string     `json:"source,omitempty"` // stream | poll | sent
	SentAt    time.Time  `json:"sentAt"`
	DeletedAt *time.Time `json:"deletedAt,omitempty"`
}

// DingTalkVoiceProfile stores the distilled personal communication style learned from the user's own DingTalk messages.
type DingTalkVoiceProfile struct {
	Ready                  bool      `json:"ready"`
	Learning               bool      `json:"learning,omitempty"`
	Summary                string    `json:"summary,omitempty"`
	StyleGuide             string    `json:"styleGuide,omitempty"`
	Traits                 []string  `json:"traits,omitempty"`
	FrequentPhrases        []string  `json:"frequentPhrases,omitempty"`
	AvoidPatterns          []string  `json:"avoidPatterns,omitempty"`
	RepresentativeExamples []string  `json:"representativeExamples,omitempty"`
	SampleCount            int       `json:"sampleCount"`
	LearnedSampleCount     int       `json:"learnedSampleCount"`
	LastSampleFingerprint  string    `json:"lastSampleFingerprint,omitempty"`
	Engine                 string    `json:"engine,omitempty"`
	UpdatedAt              time.Time `json:"updatedAt,omitempty"`
	LastCollectAt          time.Time `json:"lastCollectAt,omitempty"`
	LastError              string    `json:"lastError,omitempty"`
}

// PolishReplyRequest requests AI-styled drafting/polishing for a DingTalk reply.
type PolishReplyRequest struct {
	TaskID        string                `json:"taskId"`
	Draft         string                `json:"draft"`
	Style         string                `json:"style"` // my_voice | professional | tech_report | sync_progress | schedule | one_liner | custom
	CustomPrompt  string                `json:"customPrompt,omitempty"`
	Target        string                `json:"target,omitempty"`
	Engine        string                `json:"engine,omitempty"` // optional per-request AI station/engine override
	RefMsgID      string                `json:"refMsgId,omitempty"`
	RefSenderName string                `json:"refSenderName,omitempty"`
	RefText       string                `json:"refText,omitempty"`
	Mentions      []string              `json:"mentions,omitempty"`
	VoiceProfile  *DingTalkVoiceProfile `json:"voiceProfile,omitempty"`
}

// PolishReplyResult holds the polished DingTalk reply text and engine attribution.
type PolishReplyResult struct {
	Reply       string `json:"reply"`
	Engine      string `json:"engine"`
	StyleLabel  string `json:"styleLabel"`
	Fallback    bool   `json:"fallback,omitempty"`
	ErrorDetail string `json:"errorDetail,omitempty"`
}

// SubtaskTargetStatus carries an individual target workflow status override for one subtask in a batch close/accept.
type SubtaskTargetStatus struct {
	TaskID     string `json:"taskId"`
	StatusID   string `json:"statusId"`
	StatusName string `json:"statusName"`
}

// GenerateCloseCommentRequest requests an AI-generated completion / status-transition comment.
type GenerateCloseCommentRequest struct {
	TaskID       string   `json:"taskId"`
	Draft        string   `json:"draft"`
	Style        string   `json:"style"` // concise | bugfix | qa_handoff | detailed | custom
	CustomPrompt string   `json:"customPrompt,omitempty"`
	Engine       string   `json:"engine,omitempty"`
	SubtaskIDs   []string `json:"subtaskIds,omitempty"`
}

// GenerateCloseCommentResult holds the AI-generated completion comment and engine metadata.
type GenerateCloseCommentResult struct {
	Comment     string `json:"comment"`
	Engine      string `json:"engine"`
	StyleLabel  string `json:"styleLabel"`
	Fallback    bool   `json:"fallback,omitempty"`
	ErrorDetail string `json:"errorDetail,omitempty"`
}

// TaskBatchRecommendation describes one AI-recommended batch grouping of pending inbox tasks.
type TaskBatchRecommendation struct {
	ID               string   `json:"id"`
	Title            string   `json:"title"`
	Reason           string   `json:"reason"`
	TaskIDs          []string `json:"taskIds"`
	SuggestedRepo    string   `json:"suggestedRepo,omitempty"`
	SuggestedStation string   `json:"suggestedStation,omitempty"`
	Strategy         string   `json:"strategy"` // merge | split
	RiskNote         string   `json:"riskNote,omitempty"`
	Confidence       string   `json:"confidence,omitempty"` // high | medium
}

// SmartRecommendResult holds AI batching recommendations for current inbox tasks.
type SmartRecommendResult struct {
	Groups      []TaskBatchRecommendation `json:"groups"`
	SoloTaskIDs []string                  `json:"soloTaskIds,omitempty"`
	Summary     string                    `json:"summary"`
	Engine      string                    `json:"engine"`
	Fallback    bool                      `json:"fallback,omitempty"`
	ErrorDetail string                    `json:"errorDetail,omitempty"`
	GeneratedAt string                    `json:"generatedAt"`
	InboxCount  int                       `json:"inboxCount"`
	Fingerprint string                    `json:"fingerprint"`
}

// AutomationTrigger defines when an automation rule fires.
type AutomationTrigger struct {
	Kind            string `json:"kind"` // cron | interval | daily | weekly | manual | event
	CronExpr        string `json:"cronExpr,omitempty"`
	IntervalMinutes int    `json:"intervalMinutes,omitempty"`
	TimeOfDay       string `json:"timeOfDay,omitempty"` // HH:MM (local time)
	Weekdays        []int  `json:"weekdays,omitempty"`  // 0=Sun..6=Sat
	EventKind       string `json:"eventKind,omitempty"` // task_completed | task_failed
}

// AutomationCallback defines a post-execution notification or downstream action.
type AutomationCallback struct {
	ID             string            `json:"id"`
	Kind           string            `json:"kind"` // webhook | dingtalk | notify | create_task
	Enabled        bool              `json:"enabled"`
	OnStatus       string            `json:"onStatus,omitempty"` // all | completed | failed
	URL            string            `json:"url,omitempty"`
	Headers        map[string]string `json:"headers,omitempty"`
	Secret         string            `json:"secret,omitempty"`
	DingTalkTarget string            `json:"dingTalkTarget,omitempty"`
	DingTalkMode   string            `json:"dingTalkMode,omitempty"` // group | dm
	FollowUpTitle  string            `json:"followUpTitle,omitempty"`
	FollowUpPrompt string            `json:"followUpPrompt,omitempty"`
}

// AutomationRule represents a full closed-loop scheduled or event-driven agent automation.
type AutomationRule struct {
	ID             string               `json:"id"`
	SyncKey        string               `json:"syncKey,omitempty"`
	RunOnHostID    string               `json:"runOnHostId,omitempty"`
	Name           string               `json:"name"`
	Description    string               `json:"description,omitempty"`
	Enabled        bool                 `json:"enabled"`
	Trigger        AutomationTrigger    `json:"trigger"`
	Prompt         string               `json:"prompt"`
	StationID      StationID            `json:"stationId"`
	SubAgent       string               `json:"subAgent,omitempty"`
	Model          string               `json:"model,omitempty"`
	Effort          string               `json:"effort,omitempty"`
	RepoPath        string               `json:"repoPath,omitempty"`
	RepoCanonicalID string               `json:"repoCanonicalId,omitempty"`
	IsCodeTask      bool                 `json:"isCodeTask"`
	PermissionMode PermissionMode       `json:"permissionMode,omitempty"`
	Sandbox        string               `json:"sandbox,omitempty"`
	AutoAccept     bool                 `json:"autoAccept,omitempty"`
	SkipIfRunning  bool                 `json:"skipIfRunning,omitempty"`
	MaxRetainRuns  int                  `json:"maxRetainRuns,omitempty"` // 0 = unlimited; max finished runs kept per rule
	MaxRetainDays  int                  `json:"maxRetainDays,omitempty"` // 0 = unlimited; max age in days for finished runs
	Callbacks      []AutomationCallback `json:"callbacks,omitempty"`
	LastRunAt      *time.Time           `json:"lastRunAt,omitempty"`
	NextRunAt      *time.Time           `json:"nextRunAt,omitempty"`
	LastStatus     string               `json:"lastStatus,omitempty"` // running | completed | failed
	RunCount       int                  `json:"runCount,omitempty"`
	CreatedAt      time.Time            `json:"createdAt"`
	UpdatedAt      time.Time            `json:"updatedAt"`
}

// AutomationCallbackResult records the delivery outcome of one callback invocation.
type AutomationCallbackResult struct {
	CallbackID string    `json:"callbackId"`
	Kind       string    `json:"kind"`
	Success    bool      `json:"success"`
	StatusCode int       `json:"statusCode,omitempty"`
	Detail     string    `json:"detail,omitempty"`
	SentAt     time.Time `json:"sentAt"`
}

// AutomationRun records one execution instance of an AutomationRule and its callback audit trail.
type AutomationRun struct {
	ID              string                     `json:"id"`
	AutomationID    string                     `json:"automationId"`
	AutomationName  string                     `json:"automationName"`
	HostID          string                     `json:"hostId,omitempty"`
	TriggerReason   string                     `json:"triggerReason"` // cron | interval | daily | weekly | manual | event
	TaskID          string                     `json:"taskId,omitempty"`
	Status          string                     `json:"status"` // running | completed | failed
	StartedAt       time.Time                  `json:"startedAt"`
	FinishedAt      *time.Time                 `json:"finishedAt,omitempty"`
	DurationSec     int                        `json:"durationSec,omitempty"`
	Summary         string                     `json:"summary,omitempty"`
	Error           string                     `json:"error,omitempty"`
	CallbackResults []AutomationCallbackResult `json:"callbackResults,omitempty"`
}

// AutomationDraftRequest asks the AI helper to create or refine an AutomationRule from natural language.
type AutomationDraftRequest struct {
	Description     string          `json:"description"`
	CurrentDraft    *AutomationRule `json:"currentDraft,omitempty"`
	History         []string        `json:"history,omitempty"`
	PreferredEngine string          `json:"preferredEngine,omitempty"`
	RequestID       string          `json:"requestId,omitempty"`
}

// AutomationDraftResult returns an AI-generated (or heuristic fallback) AutomationRule draft for review/editing.
type AutomationDraftResult struct {
	Rule        AutomationRule `json:"rule"`
	Summary     string         `json:"summary"`
	Engine      string         `json:"engine"`
	Fallback    bool           `json:"fallback,omitempty"`
	ErrorDetail string         `json:"errorDetail,omitempty"`
	NextRunHint string         `json:"nextRunHint,omitempty"`
}

// ChatReference links an explicit task or code review item into a freeform AI chat message (@Task / @MR).
type ChatReference struct {
	Kind  string `json:"kind"`          // "task" | "codereview"
	ID    string `json:"id"`            // task ID or code review ID
	Label string `json:"label"`         // display badge
	Sub   string `json:"sub,omitempty"` // optional subtitle (status / repo / project)
}

// ChatAttachment records a saved image or file attached to a chat message.
type ChatAttachment struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	MimeType   string `json:"mimeType,omitempty"`
	Path       string `json:"path,omitempty"`
	Size       int64  `json:"size,omitempty"`
	IsImage    bool   `json:"isImage,omitempty"`
	BlobSHA256 string `json:"blobSha256,omitempty"`
}

// ChatMessage is a single user or assistant turn inside a freeform ChatSession.
type ChatMessage struct {
	ID          string           `json:"id"`
	SessionID   string           `json:"sessionId"`
	Role        string           `json:"role"` // "user" | "assistant"
	Content     string           `json:"content"`
	Attachments []ChatAttachment `json:"attachments,omitempty"`
	Refs        []ChatReference  `json:"refs,omitempty"`
	Engine      string           `json:"engine,omitempty"`
	DurationMs  int64            `json:"durationMs,omitempty"`
	Stopped     bool             `json:"stopped,omitempty"`
	Error       string           `json:"error,omitempty"`
	CreatedAt   time.Time        `json:"createdAt"`
}

// ChatQueuedMessage represents a pending user prompt waiting to be auto-sent after the active turn finishes.
type ChatQueuedMessage struct {
	ID          string           `json:"id"`
	Content     string           `json:"content"`
	Attachments []ChatAttachment `json:"attachments,omitempty"`
	Refs        []ChatReference  `json:"refs,omitempty"`
	CreatedAt   time.Time        `json:"createdAt"`
}

// ChatSession is a persistent, non-task-driven AI conversation synced between Desktop and Mobile.
type ChatSession struct {
	ID                  string              `json:"id"`
	SyncKey             string              `json:"syncKey,omitempty"`
	Title               string              `json:"title"`
	TitleCustomized     bool                `json:"titleCustomized,omitempty"`
	Pinned              bool                `json:"pinned,omitempty"`
	StationID           StationID           `json:"stationId,omitempty"` // "" = auto
	SubAgent            string              `json:"subAgent,omitempty"`
	Model               string              `json:"model,omitempty"`
	Effort              string              `json:"effort,omitempty"`
	RepoPath            string              `json:"repoPath,omitempty"` // optional local repo
	RepoCanonicalID     string              `json:"repoCanonicalId,omitempty"`
	TargetHostID        string              `json:"targetHostId,omitempty"` // preferred execution host ("" = local/default)
	ActiveHostID        string              `json:"activeHostId,omitempty"`
	NativeSessionID     string              `json:"nativeSessionId,omitempty"` // underlying CLI conversation/session UUID for native resume
	NativeEngine        string              `json:"nativeEngine,omitempty"`    // canonical station key owning NativeSessionID (e.g. "agy", "claude")
	IncludeWorkspaceCtx bool                `json:"includeWorkspaceCtx"`
	LastPreview         string              `json:"lastPreview,omitempty"`
	MessageCount        int                 `json:"messageCount,omitempty"`
	Running             bool                `json:"running,omitempty"`
	RemoteRunning       bool                `json:"remoteRunning,omitempty"`
	QueuedMessages      []ChatQueuedMessage `json:"queuedMessages,omitempty"`
	CreatedAt           time.Time           `json:"createdAt"`
	UpdatedAt           time.Time           `json:"updatedAt"`
}

// ChatSessionDetail returns a chat session with all its messages and active streaming text if running.
type ChatSessionDetail struct {
	Session         ChatSession   `json:"session"`
	Messages        []ChatMessage `json:"messages"`
	Running         bool          `json:"running,omitempty"`
	RemoteRunning   bool          `json:"remoteRunning,omitempty"`
	ActiveHostID    string        `json:"activeHostId,omitempty"`
	StreamingText     string        `json:"streamingText,omitempty"`
	StreamingEngine   string        `json:"streamingEngine,omitempty"`
	StreamingActivity string        `json:"streamingActivity,omitempty"`
}

// SendChatMessageRequest submits a user message into a chat session (creating a session if sessionId is empty).
type SendChatMessageRequest struct {
	SessionID           string            `json:"sessionId,omitempty"`
	SessionSyncKey      string            `json:"sessionSyncKey,omitempty"`
	Content             string            `json:"content"`
	Attachments         []AttachmentInput `json:"attachments,omitempty"`
	Refs                []ChatReference   `json:"refs,omitempty"`
	StationID           StationID         `json:"stationId,omitempty"`
	SubAgent            string            `json:"subAgent,omitempty"`
	Model               string            `json:"model,omitempty"`
	Effort              string            `json:"effort,omitempty"`
	RepoPath            string            `json:"repoPath,omitempty"`
	RepoCanonicalID     string            `json:"repoCanonicalId,omitempty"`
	TargetHostID        string            `json:"targetHostId,omitempty"`
	IncludeWorkspaceCtx *bool             `json:"includeWorkspaceCtx,omitempty"`
	QueueMode           string            `json:"queueMode,omitempty"` // "" | "now" | "queue"
	RequestID           string            `json:"requestId,omitempty"`
}

// AdoptExternalSessionRequest attaches an already-running external agent session (Orca tab,
// standalone CLI like agy/claude/codex/cursor, or another desktop/IDE MCP client) into StarHelm
// without restarting or interrupting the active conversation.
type AdoptExternalSessionRequest struct {
	TaskID                 string `json:"taskId,omitempty"`
	Title                  string `json:"title,omitempty"`
	Description            string `json:"description,omitempty"`
	Priority               string `json:"priority,omitempty"`
	RepoPath               string `json:"repoPath,omitempty"`
	Engine                 string `json:"engine,omitempty"`
	SessionID              string `json:"sessionId,omitempty"`
	TranscriptPath         string `json:"transcriptPath,omitempty"`
	OrcaPaneKey            string `json:"orcaPaneKey,omitempty"`
	Summary                string `json:"summary,omitempty"`
	Status                 string `json:"status,omitempty"` // "" | "running" | "review"
	IncludeExistingChanges *bool  `json:"includeExistingChanges,omitempty"`
	// Auto-enriched by StarHelm MCP server from the caller's process environment:
	CallerCwd          string `json:"callerCwd,omitempty"`
	CallerEnvEngine    string `json:"callerEnvEngine,omitempty"`
	CallerEnvSessionID string `json:"callerEnvSessionId,omitempty"`
}

// AdoptExternalSessionResult reports the adopted task and live attachment capabilities.
type AdoptExternalSessionResult struct {
	Task               *Task  `json:"task"`
	Created            bool   `json:"created"`
	AlreadyAdopted     bool   `json:"alreadyAdopted,omitempty"`
	AttachMode         string `json:"attachMode"` // orca | t3code | transcript | external
	Engine             string `json:"engine"`
	SessionID          string `json:"sessionId,omitempty"`
	TranscriptPath     string `json:"transcriptPath,omitempty"`
	FileCount          int    `json:"fileCount"`
	BidirectionalSteer bool   `json:"bidirectionalSteer"`
	Message            string `json:"message"`
}

// ChatToTaskDraft is a structured local task draft converted from an AI chat reply.
type ChatToTaskDraft struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	RepoPath    string `json:"repoPath,omitempty"`
	IsCodeTask  bool   `json:"isCodeTask,omitempty"`
}

// AttachmentInput carries a clipboard screenshot or dragged file uploaded from the UI.
type AttachmentInput struct {
	Name       string `json:"name"`
	MimeType   string `json:"mimeType"`
	DataBase64 string `json:"dataBase64"`
	BlobSHA256 string `json:"blobSha256,omitempty"`
}

// IncomingTasksPayload notifies the UI of newly arrived tasks after startup sync.
type IncomingTasksPayload struct {
	Tasks       []Task `json:"tasks"`
	TimeoutSec  int    `json:"timeoutSec"`
	SoundPlayed bool   `json:"soundPlayed,omitempty"`
}

// CommentUpdatedPayload notifies the UI when remote comments on a task are added, edited, or deleted.
type CommentUpdatedPayload struct {
	TaskID    string        `json:"taskId"`
	TaskTitle string        `json:"taskTitle"`
	SourceKey string        `json:"sourceKey,omitempty"`
	Author    string        `json:"author,omitempty"`
	Kind      string        `json:"kind,omitempty"` // "new" | "edited"
	Snippet   string        `json:"snippet,omitempty"`
	Comments  []TaskComment `json:"comments"`
}

// CheckpointCreatedPayload notifies the UI to pop up the centered decision modal for a task.
type CheckpointCreatedPayload struct {
	TaskID       string `json:"taskId"`
	CheckpointID string `json:"checkpointId"`
}

// DashboardDailyPoint captures daily task inflow, completions, and agent runtime.
type DashboardDailyPoint struct {
	Date       string `json:"date"`       // YYYY-MM-DD
	Label      string `json:"label"`      // MM-DD
	Created    int    `json:"created"`    // newly created/synced tasks on this date
	Completed  int    `json:"completed"`  // completed tasks on this date
	ElapsedSec int    `json:"elapsedSec"` // agent execution seconds attributed to this date
}

// DashboardSourceStat aggregates counts per task origin (Yunxiao, Dida365, DingTalk, Local).
type DashboardSourceStat struct {
	Source    string `json:"source"`
	Label     string `json:"label"`
	Total     int    `json:"total"`
	Inbox     int    `json:"inbox"`
	Active    int    `json:"active"`
	Completed int    `json:"completed"`
}

// DashboardStationStat aggregates throughput and execution time per agent station.
type DashboardStationStat struct {
	StationID       string `json:"stationId"`
	StationName     string `json:"stationName"`
	Dispatched      int    `json:"dispatched"`
	Completed       int    `json:"completed"`
	Active          int    `json:"active"`
	Failed          int    `json:"failed"`
	TotalElapsedSec int    `json:"totalElapsedSec"`
	AvgElapsedSec   int    `json:"avgElapsedSec"`
}

// DashboardTaskItem is a compact task highlight shown in the Dashboard's completed/active feed.
type DashboardTaskItem struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Status      string `json:"st"`
	SourceLabel string `json:"srcLbl"`
	Project     string `json:"project,omitempty"`
	StationName string `json:"bayName,omitempty"`
	ElapsedSec  int    `json:"sec"`
	Summary     string `json:"summary,omitempty"`
	CompletedAt string `json:"completedAt,omitempty"` // local MM-DD HH:MM or HH:MM
}

// DashboardFocusItem highlights an urgent task that needs immediate action from the Dashboard.
type DashboardFocusItem struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Status      string `json:"st"`
	Category    string `json:"category"` // attention | due | high_inbox
	Reason      string `json:"reason"`
	SourceLabel string `json:"srcLbl"`
	Project     string `json:"project,omitempty"`
	Requester   string `json:"requester,omitempty"`
	StationName string `json:"bayName,omitempty"`
	Due         string `json:"due,omitempty"`
	Priority    int    `json:"priority,omitempty"`
	CanQuickRun bool   `json:"canQuickRun,omitempty"`
}

// DashboardGroupStat aggregates task load by project/channel or requester.
type DashboardGroupStat struct {
	Name       string `json:"name"`
	Total      int    `json:"total"`
	Open       int    `json:"open"`
	Completed  int    `json:"completed"`
	ElapsedSec int    `json:"elapsedSec"`
}

// DashboardStats holds all aggregated metrics for the StarHelm Data Dashboard panel.
type DashboardStats struct {
	Days                  int                    `json:"days"`
	GeneratedAt           string                 `json:"generatedAt"`
	TotalTasks            int                    `json:"totalTasks"`
	InboxCount            int                    `json:"inboxCount"`
	OverdueCount          int                    `json:"overdueCount"`
	RunningCount          int                    `json:"runningCount"`
	QueuedCount           int                    `json:"queuedCount"`
	NeedsMeCount          int                    `json:"needsMeCount"`
	ReviewCount           int                    `json:"reviewCount"`
	FailedCount           int                    `json:"failedCount"`
	PendingWritebackCount int                    `json:"pendingWritebackCount"`
	AvgInboxWaitSec       int                    `json:"avgInboxWaitSec"`
	NetCleared            int                    `json:"netCleared"`
	TodayCompleted        int                    `json:"todayCompleted"`
	YesterdayCompleted    int                    `json:"yesterdayCompleted"`
	RangeCompleted        int                    `json:"rangeCompleted"`
	RangeCreated          int                    `json:"rangeCreated"`
	AllCompleted          int                    `json:"allCompleted"`
	TodayElapsedSec       int                    `json:"todayElapsedSec"`
	RangeElapsedSec       int                    `json:"rangeElapsedSec"`
	AvgElapsedSec         int                    `json:"avgElapsedSec"`
	Daily                 []DashboardDailyPoint  `json:"daily"`
	BySource              []DashboardSourceStat  `json:"bySource"`
	ByStation             []DashboardStationStat `json:"byStation"`
	ByProject             []DashboardGroupStat   `json:"byProject"`
	ByRequester           []DashboardGroupStat   `json:"byRequester"`
	FocusItems            []DashboardFocusItem   `json:"focusItems"`
	TodayDone             []DashboardTaskItem    `json:"todayDone"`
	RecentDone            []DashboardTaskItem    `json:"recentDone"`
	WeeklyDone            []DashboardTaskItem    `json:"weeklyDone"`
	WeeklyActive          []DashboardTaskItem    `json:"weeklyActive"`
}

// =========================================================================
// Smart Suite Domain Contracts (#1-#10, #12-#15, #17-#22, #24-#26)
// =========================================================================

// WorkspaceBaseline snapshots the repository HEAD and pre-existing dirty file hashes before dispatch (#14)
// so surgical rollback only reverts agent-touched files and never touches user's pre-existing local edits.
type WorkspaceBaseline struct {
	RepoPath         string            `json:"repoPath,omitempty"`
	Commit           string            `json:"commit,omitempty"`
	Branch           string            `json:"branch,omitempty"`
	PreExistingDirty map[string]string `json:"preExistingDirty,omitempty"` // relPath -> sha256 hex or "deleted"
	CapturedAt       time.Time         `json:"capturedAt"`
}

// RollbackPreview lists exact agent-touched files eligible for surgical rollback vs protected user files (#14).
type RollbackPreview struct {
	TaskID             string   `json:"taskId"`
	WorkspacePath      string   `json:"workspacePath"`
	BaselineBranch     string   `json:"baselineBranch,omitempty"`
	BaselineCommit     string   `json:"baselineCommit,omitempty"`
	ToRevert           []string `json:"toRevert"`
	ToDelete           []string `json:"toDelete"`
	ProtectedUserFiles []string `json:"protectedUserFiles"`
	Summary            string   `json:"summary"`
}

// RollbackResult summarizes the outcome of a surgical agent-only rollback (#14).
type RollbackResult struct {
	TaskID             string   `json:"taskId"`
	RevertedFiles      []string `json:"revertedFiles"`
	DeletedFiles       []string `json:"deletedFiles"`
	ProtectedUserFiles []string `json:"protectedUserFiles"`
	Summary            string   `json:"summary"`
}

// ReviewFinding is an individual issue surfaced by independent cross-review (#20).
type ReviewFinding struct {
	ID         string     `json:"id"`
	Severity   string     `json:"severity"` // high | medium | low
	File       string     `json:"file,omitempty"`
	Line       int        `json:"line,omitempty"`
	Title      string     `json:"title"`
	Detail     string     `json:"detail"`
	Suggestion string     `json:"suggestion,omitempty"`
	Resolved   bool       `json:"resolved,omitempty"`
	SentAt     *time.Time `json:"sentAt,omitempty"`
}

// ReviewChecklistItem maps a requirement point to changed files and verification evidence (#12).
type ReviewChecklistItem struct {
	ID          string   `json:"id"`
	Requirement string   `json:"requirement"`
	Status      string   `json:"status"` // verified | partial | unverified
	Files       []string `json:"files,omitempty"`
	Evidence    string   `json:"evidence,omitempty"`
}

// ReviewChecklist aggregates the structured review table for a task (#12).
type ReviewChecklist struct {
	TaskID      string                `json:"taskId"`
	Items       []ReviewChecklistItem `json:"items"`
	Summary     string                `json:"summary"`
	Engine      string                `json:"engine"`
	GeneratedAt string                `json:"generatedAt"`
}

// FileDiffResult returns a scoped unified diff for inline review (#12).
type FileDiffResult struct {
	TaskID    string `json:"taskId"`
	FilePath  string `json:"filePath"`
	Diff      string `json:"diff"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	IsNew     bool   `json:"isNew,omitempty"`
	IsBinary  bool   `json:"isBinary,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// ReworkRecord logs a verified rework event (e.g., Yunxiao reopen after delivery) (#4/#19).
type ReworkRecord struct {
	ID           string    `json:"id"`
	Reason       string    `json:"reason"`
	SourceStatus string    `json:"sourceStatus,omitempty"`
	PrevSummary  string    `json:"prevSummary,omitempty"`
	HappenedAt   time.Time `json:"happenedAt"`
}

// QualityLesson is a distilled rule learned from past rework/defects that feeds back into preflight & prompts (#4).
type QualityLesson struct {
	ID            string    `json:"id"`
	Project       string    `json:"project,omitempty"`
	Repo          string    `json:"repo,omitempty"`
	Title         string    `json:"title"`
	Rule          string    `json:"rule"`
	EvidenceCount int       `json:"evidenceCount"`
	SourceTaskIDs []string  `json:"sourceTaskIds,omitempty"`
	Enabled       bool       `json:"enabled"`
	CreatedAt     time.Time  `json:"createdAt"`
	UpdatedAt     time.Time  `json:"updatedAt"`
	DeletedAt     *time.Time `json:"deletedAt,omitempty"`
}

// ReworkProjectStat aggregates delivery and rework metrics per project/repo (#19).
type ReworkProjectStat struct {
	Name          string  `json:"name"`
	Delivered     int     `json:"delivered"`
	FirstPass     int     `json:"firstPass"`
	ReworkTasks   int     `json:"reworkTasks"`
	ReworkEvents  int     `json:"reworkEvents"`
	FirstPassRate float64 `json:"firstPassRate"`
}

// ReworkSampleItem summarizes a recent reworked task for quick review/retrospective (#4/#19).
type ReworkSampleItem struct {
	TaskID       string `json:"taskId"`
	Title        string `json:"title"`
	Project      string `json:"project,omitempty"`
	Repo         string `json:"repo,omitempty"`
	ReworkCount  int    `json:"reworkCount"`
	LatestReason string `json:"latestReason,omitempty"`
	HappenedAt   string `json:"happenedAt,omitempty"`
}

// QualityRadarStats powers the Dashboard Quality & Efficiency Radar view (#4/#19).
type QualityRadarStats struct {
	Days                 int                 `json:"days"`
	GeneratedAt          string              `json:"generatedAt"`
	TotalDelivered       int                 `json:"totalDelivered"`
	FirstPassCount       int                 `json:"firstPassCount"`
	FirstPassRate        float64             `json:"firstPassRate"`
	TotalReworkTasks     int                 `json:"totalReworkTasks"`
	TotalReworkEvents    int                 `json:"totalReworkEvents"`
	AvgCheckpointWaitSec int                 `json:"avgCheckpointWaitSec"`
	TopReworkProjects    []ReworkProjectStat `json:"topReworkProjects"`
	RecentReworks        []ReworkSampleItem  `json:"recentReworks"`
	Lessons              []QualityLesson     `json:"lessons"`
}

// SimilarTaskMatch represents a historically completed task relevant to the current task (#13).
type SimilarTaskMatch struct {
	TaskID        string   `json:"taskId"`
	Title         string   `json:"title"`
	SourceProject string   `json:"sourceProject,omitempty"`
	Repo          string   `json:"repo,omitempty"`
	Score         float64  `json:"score"`
	Summary       string   `json:"summary,omitempty"`
	Files         []string `json:"files,omitempty"`
	CompletedAt   string   `json:"completedAt,omitempty"`
}

// ConflictWarning warns about overlapping repo/branch/files between active tasks (#3).
type ConflictWarning struct {
	Severity        string   `json:"severity"` // high | medium
	OtherTaskID     string   `json:"otherTaskId"`
	OtherTaskTitle  string   `json:"otherTaskTitle"`
	OtherTaskStatus string   `json:"otherTaskStatus"`
	RepoPath        string   `json:"repoPath,omitempty"`
	BranchName      string   `json:"branchName,omitempty"`
	OverlapFiles    []string `json:"overlapFiles,omitempty"`
	Message         string   `json:"message"`
	SuggestedAction string   `json:"suggestedAction"` // worktree | depend | review
}

// PreflightReport combines pre-dispatch requirement clarity, repo match, pitfalls, similar history, and conflict radar (#1/#3/#13).
type PreflightReport struct {
	TaskID          string             `json:"taskId"`
	ClarityScore    int                `json:"clarityScore"` // 0-100
	ClarityLevel    string             `json:"clarityLevel"` // good | warn | sparse
	Issues          []string           `json:"issues,omitempty"`
	SuggestedRepo   string             `json:"suggestedRepo,omitempty"`
	SuggestedBranch string             `json:"suggestedBranch,omitempty"`
	FollowUpDraft   string             `json:"followUpDraft,omitempty"`
	Lessons         []QualityLesson    `json:"lessons,omitempty"`
	SimilarTasks    []SimilarTaskMatch `json:"similarTasks,omitempty"`
	Conflicts       []ConflictWarning  `json:"conflicts,omitempty"`
	Engine          string             `json:"engine"`
}

// SplitRoleAssignee remembers the preferred Yunxiao assignee for a functional role (app, algorithm, backend_other, etc.).
type SplitRoleAssignee struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// YunxiaoProjectOption describes an available Yunxiao target project for creating split work items.
type YunxiaoProjectOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// YunxiaoWorkitemTypeOption describes an available child work item type on Yunxiao (e.g. Task, Req, or Bug).
type YunxiaoWorkitemTypeOption struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Category      string `json:"category"` // "Task" | "Req" | "Bug"
	SubCompatible bool   `json:"subCompatible,omitempty"`
	SystemDefault bool   `json:"systemDefault,omitempty"`
}

// YunxiaoSprintOption describes a selectable sprint (迭代) in the target Yunxiao project.
type YunxiaoSprintOption struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status,omitempty"` // DOING | TODO | ARCHIVED
	StartDate string `json:"startDate,omitempty"`
	EndDate   string `json:"endDate,omitempty"`
}

// YunxiaoVersionOption describes a selectable version (版本) in the target Yunxiao project.
type YunxiaoVersionOption struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Status string `json:"status,omitempty"` // DOING | TODO | ARCHIVED
}

// SplitChildRecord tracks a subtask split from a parent requirement (both local self-owned tasks
// and Yunxiao cross-role collaboration subtasks assigned to APP / Algorithm / other Backend developers).
type SplitChildRecord struct {
	ID                string     `json:"id"`
	Title             string     `json:"title"`
	Role              string     `json:"role"`                         // app | algorithm | backend_self | backend_other | frontend | qa | other
	RoleLabel         string     `json:"roleLabel,omitempty"`          // human display label
	ServiceName       string     `json:"serviceName,omitempty"`        // optional repo / service / platform name
	Description        string     `json:"description,omitempty"`
	Acceptance         string     `json:"acceptance,omitempty"`
	YunxiaoDescription string     `json:"yunxiaoDescription,omitempty"`
	Rationale          string     `json:"rationale,omitempty"`
	OwnerScope        string     `json:"ownerScope"`                   // "self" | "other"
	AssigneeID        string     `json:"assigneeId,omitempty"`
	AssigneeName      string     `json:"assigneeName,omitempty"`
	AssigneeReason    string     `json:"assigneeReason,omitempty"`     // local-only reference explaining why this assignee was chosen; NEVER written to Yunxiao
	WorkitemCategory  string     `json:"workitemCategory,omitempty"`   // "Task" | "Req" | "Bug"
	WorkitemTypeID    string     `json:"workitemTypeId,omitempty"`
	WorkitemTypeName  string     `json:"workitemTypeName,omitempty"`
	SprintID          string     `json:"sprintId,omitempty"`
	SprintName        string     `json:"sprintName,omitempty"`
	VersionIDs        []string   `json:"versionIds,omitempty"`
	ParticipantIDs    []string   `json:"participantIds,omitempty"`
	TrackerIDs        []string   `json:"trackerIds,omitempty"`
	VerifierID        string         `json:"verifierId,omitempty"`
	Attachments       []SplitRefFile `json:"attachments,omitempty"`
	YunxiaoOrgID      string         `json:"yunxiaoOrgId,omitempty"`
	YunxiaoProjectID  string     `json:"yunxiaoProjectId,omitempty"`
	YunxiaoID         string     `json:"yunxiaoId,omitempty"`
	YunxiaoSerial     string     `json:"yunxiaoSerial,omitempty"`
	YunxiaoURL        string     `json:"yunxiaoUrl,omitempty"`
	YunxiaoStatus     string     `json:"yunxiaoStatus,omitempty"`
	RelationType      string     `json:"relationType,omitempty"`       // "PARENT_CHILD" | "ASSOCIATED"
	LocalTaskID       string     `json:"localTaskId,omitempty"`
	DependsOnChildIDs []string   `json:"dependsOnChildIds,omitempty"`
	DependsOnLabels   []string   `json:"dependsOnLabels,omitempty"`
	SyncError         string     `json:"syncError,omitempty"`
	CreatedAt         time.Time  `json:"createdAt"`
	StatusUpdatedAt   *time.Time `json:"statusUpdatedAt,omitempty"`
}

// SyncSplitChildrenResult reports the outcome of syncing/binding existing Yunxiao sub work items into parent.SplitChildren.
type SyncSplitChildrenResult struct {
	SplitChildren []SplitChildRecord `json:"splitChildren"`
	AddedCount    int                `json:"addedCount"`
	UpdatedCount  int                `json:"updatedCount"`
	TotalCount    int                `json:"totalCount"`
	Warnings      []string           `json:"warnings,omitempty"`
}

// SubtaskSplitItem describes one proposed child task from AI task splitting (#22 + Requirement Decomposition).
type SubtaskSplitItem struct {
	Title              string `json:"title"`
	Description        string `json:"description"`
	Acceptance         string `json:"acceptance,omitempty"`
	YunxiaoDescription string `json:"yunxiaoDescription,omitempty"` // optional user-edited final Yunxiao markdown description (overrides auto-generated markdown when non-empty)
	DependsOnIndex     int    `json:"dependsOnIndex"` // -1 = independent; >=0 = index of predecessor in Items
	Role             string `json:"role,omitempty"`             // app | algorithm | backend_self | backend_other | frontend | qa | other
	RoleLabel        string `json:"roleLabel,omitempty"`
	ServiceName      string `json:"serviceName,omitempty"`
	Rationale        string `json:"rationale,omitempty"`
	Warning          string `json:"warning,omitempty"`          // self-contradiction or low-confidence check warning
	Locked           bool   `json:"locked,omitempty"`           // user-locked draft item preserved verbatim during incremental re-split
	OwnerScope       string `json:"ownerScope,omitempty"`       // "self" | "other"
	AssigneeID       string `json:"assigneeId,omitempty"`
	AssigneeName     string `json:"assigneeName,omitempty"`
	AssigneeReason   string `json:"assigneeReason,omitempty"`   // local-only reference explaining why this assignee was chosen; NEVER written to Yunxiao
	CreateYunxiao    bool   `json:"createYunxiao,omitempty"`    // materialize as Yunxiao work item linked to original requirement
	CreateLocalTask  *bool  `json:"createLocalTask,omitempty"`  // materialize in user's own local inbox (nil => legacy default true unless collaboration other)
	WorkitemCategory string   `json:"workitemCategory,omitempty"` // "Task" (default) | "Req" | "Bug"
	WorkitemTypeID   string   `json:"workitemTypeId,omitempty"`
	WorkitemTypeName string   `json:"workitemTypeName,omitempty"`
	SprintID         string   `json:"sprintId,omitempty"`
	SprintName       string   `json:"sprintName,omitempty"`
	VersionIDs       []string `json:"versionIds,omitempty"`
	ParticipantIDs   []string `json:"participantIds,omitempty"`
	TrackerIDs       []string `json:"trackerIds,omitempty"`
	VerifierID       string         `json:"verifierId,omitempty"`
	Attachments      []SplitRefFile `json:"attachments,omitempty"`
	YunxiaoProjectID string         `json:"yunxiaoProjectId,omitempty"` // optional target Yunxiao project override (useful for non-Yunxiao tasks)
}

// SplitRefFile describes an auto-discovered or user-attached local reference file/screenshot for task splitting.
type SplitRefFile struct {
	ID         string `json:"id,omitempty"`
	Name       string `json:"name"`
	StoredPath string `json:"storedPath"`
	IsImage    bool   `json:"isImage,omitempty"`
	Source     string `json:"source,omitempty"` // attachment | yunxiao | dida365 | dingtalk
}

// SplitRevisionTurn records one prior round in a multi-turn AI split refinement session.
type SplitRevisionTurn struct {
	Round         int      `json:"round"`
	Prompt        string   `json:"prompt,omitempty"`
	Rationale     string   `json:"rationale,omitempty"`
	ItemSummaries []string `json:"itemSummaries,omitempty"`
}

// SplitProposalOptions configures AI/rule task splitting with optional user guidance, role locks, files, and read-only code inspection.
type SplitProposalOptions struct {
	UseAI             bool                `json:"useAi"`
	Mode              string              `json:"mode,omitempty"`            // "requirement" | "steps"
	ExtraPrompt       string              `json:"extraPrompt,omitempty"`     // user-provided context, boundaries, or follow-up adjustment guidance
	LockedRoles       []string            `json:"lockedRoles,omitempty"`     // when non-empty, strictly constrain output to these roles
	InspectCode       bool                `json:"inspectCode,omitempty"`     // allow read-only codebase inspection (Read/Grep/Glob) before splitting
	CodeInspectMode   string              `json:"codeInspectMode,omitempty"` // "" | "auto" | "repos"
	RepoPath          string              `json:"repoPath,omitempty"`        // legacy single target code repository for read-only inspection
	RepoPaths         []string            `json:"repoPaths,omitempty"`       // multi-selected local code repositories for read-only inspection
	FilePaths         []string            `json:"filePaths,omitempty"`       // optional local files/screenshots attached for split analysis
	FilePathsExplicit bool                `json:"filePathsExplicit,omitempty"` // when true, strictly use only FilePaths (respecting user removals)
	DraftItems        []SubtaskSplitItem  `json:"draftItems,omitempty"`      // existing draft items for incremental refinement & locked-item preservation
	DraftRationale    string              `json:"draftRationale,omitempty"`  // previous round rationale for multi-turn refinement
	RevisionHistory   []SplitRevisionTurn `json:"revisionHistory,omitempty"` // previous rounds of split/follow-up turns
	FreshReset        bool                `json:"freshReset,omitempty"`      // when true, discard previous draft & history and split from scratch
	ProjectRules      string              `json:"projectRules,omitempty"`    // optional inline override of project split boundary rules
	Station           string              `json:"station,omitempty"`         // optional agent station override (""/"auto", "claude", "codex", "agy", "cursor", "orca", "t3code", "cloud_ai", "custom:...")
	SubAgent          string              `json:"subAgent,omitempty"`        // optional sub-agent override for host stations ("orca" | "t3code")
	Model             string              `json:"model,omitempty"`           // optional model override for the selected station
	Effort            string              `json:"effort,omitempty"`          // optional reasoning effort ("low" | "medium" | "high")
	YunxiaoProjectID      string                   `json:"yunxiaoProjectId,omitempty"`      // optional target Yunxiao project override (for non-Yunxiao tasks)
	MergedTaskIDs         []string                 `json:"mergedTaskIds,omitempty"`         // secondary related task IDs merged into this unified split
	MergedTaskIDsExplicit bool                     `json:"mergedTaskIdsExplicit,omitempty"` // when true, MergedTaskIDs is authoritative even if empty (honors unmerge)
	PrevCodeInspected     bool                     `json:"prevCodeInspected,omitempty"`     // internal hint: whether the prior round actually inspected code
	AnalyzeOnly           bool                     `json:"analyzeOnly,omitempty"`           // true for standalone "需求预审": analyze clarity/ambiguities without generating subtasks
	ClarifyFollowUp       bool                     `json:"clarifyFollowUp,omitempty"`       // true for multi-round preflight follow-up challenging/re-verifying clarification items
	PreserveDraftItems    bool                     `json:"preserveDraftItems,omitempty"`    // when true with AnalyzeOnly, keep existing draft items while refreshing Clarification
	IgnoreAmbiguityBlock  bool                     `json:"ignoreAmbiguityBlock,omitempty"`  // bypass clarify_first pause and generate default-assumption draft
	AmbiguityPolicy       string                   `json:"ambiguityPolicy,omitempty"`       // optional override: "draft_with_warning" | "clarify_first"
	Clarifications        []SplitClarificationItem `json:"clarifications,omitempty"`        // user-answered / resolved clarifications carried into re-split
}

// SplitClarificationDismissed records a clarification item that AI re-verified and eliminated
// during a multi-round preflight follow-up because it does not actually need clarification.
type SplitClarificationDismissed struct {
	ID       string `json:"id,omitempty"`
	Question string `json:"question"`
	Reason   string `json:"reason,omitempty"`
	Round    int    `json:"round,omitempty"`
}

// SplitClarificationCoverage exposes what sources AI actually inspected and what blind spots exist.
type SplitClarificationCoverage struct {
	DescCharsTotal  int      `json:"descCharsTotal,omitempty"`
	DescTruncated   bool     `json:"descTruncated,omitempty"`
	CommentCount    int      `json:"commentCount,omitempty"`
	AttachmentCount int      `json:"attachmentCount,omitempty"`
	CodeInspected   bool     `json:"codeInspected,omitempty"`
	InspectedRepos  []string `json:"inspectedRepos,omitempty"`
	CheckedFiles    []string `json:"checkedFiles,omitempty"`
	ExternalLinks   []string `json:"externalLinks,omitempty"`
	BlindSpots      []string `json:"blindSpots,omitempty"`
}

// SplitClarificationItem represents a single requirement ambiguity or missing detail discovered during AI Split.
type SplitClarificationItem struct {
	ID                string   `json:"id"`
	Severity          string   `json:"severity"`                    // "blocking" | "advisory"
	Question          string   `json:"question"`                    // Direct, natural-language question to clarify
	Evidence          string   `json:"evidence,omitempty"`          // Grounded basis: quoted spec gap / comment / code file inspected
	Confidence        string   `json:"confidence,omitempty"`        // "high" (verified) | "medium" (likely) | "low" (needs self-check)
	Impact            string   `json:"impact,omitempty"`            // Which side/module/contract is impacted if unclarified
	DefaultAssumption string   `json:"defaultAssumption,omitempty"` // Fallback assumption if stakeholder doesn't reply
	SuggestedOwner    string   `json:"suggestedOwner,omitempty"`    // Suggested person/role to confirm (e.g. 产品 / 需求提出人 / 陈念鹏)
	Resolved          bool     `json:"resolved,omitempty"`          // Marked resolved or answered by user
	Ignored           bool     `json:"ignored,omitempty"`           // Dismissed by user as unnecessary / false-positive; excluded from sync & blocking
	Answer            string   `json:"answer,omitempty"`            // User-confirmed answer or adopted default assumption
	SyncedTo          []string `json:"syncedTo,omitempty"`          // Channels already notified: "yunxiao" | "dingtalk"
}

// SplitClarificationReport summarizes requirement completeness and ambiguities for an AI Split proposal.
type SplitClarificationReport struct {
	Clarity        string                        `json:"clarity"`                  // "clear" | "minor_gaps" | "needs_clarification"
	Summary        string                        `json:"summary,omitempty"`        // One-line assessment of requirement clarity
	Items          []SplitClarificationItem      `json:"items,omitempty"`          // Ordered list of blocking & advisory questions
	DismissedItems []SplitClarificationDismissed `json:"dismissedItems,omitempty"` // Previously raised items verified & eliminated in follow-up rounds
	Coverage       *SplitClarificationCoverage   `json:"coverage,omitempty"`       // Grounded inspection scope & blind-spot disclosure
	ReviewRound    int                           `json:"reviewRound,omitempty"`    // Multi-round preflight/clarification verification round counter
	DraftHeld      bool                          `json:"draftHeld,omitempty"`      // True when draft items were withheld (clarify_first or analyze_only)
	PolicyApplied  string                        `json:"policyApplied,omitempty"`  // "draft_with_warning" | "clarify_first" | "analyze_only"
	LastSyncedAt   string                        `json:"lastSyncedAt,omitempty"`
	LastSyncedTo   []string                      `json:"lastSyncedTo,omitempty"`
}

// SyncSplitClarificationRequest posts a clarification prompt or confirmed decision back to Yunxiao/DingTalk.
type SyncSplitClarificationRequest struct {
	TaskID  string   `json:"taskId"`
	Target  string   `json:"target"`            // "yunxiao" | "dingtalk"
	Content string   `json:"content"`           // Editable natural-language message to post
	ItemIDs []string `json:"itemIds,omitempty"` // Clarification item IDs covered by this sync
	Mode    string   `json:"mode,omitempty"`    // "ask" | "confirm"
}

// SplitRelatedTaskHint alerts when another open task is a parent/child/sibling of the same requirement
// (e.g. parent WTFP-1783 and colleague-split child WTFP-1798) to prevent duplicate splitting.
type SplitRelatedTaskHint struct {
	TaskID             string `json:"taskId"`
	Serial             string `json:"serial,omitempty"`
	Title              string `json:"title"`
	Relation           string `json:"relation"` // "parent" | "child" | "sibling"
	SplitChildrenCount int    `json:"splitChildrenCount,omitempty"`
	SplitJobStatus     string `json:"splitJobStatus,omitempty"`
	SplitReviewed      bool   `json:"splitReviewed,omitempty"`
}

// SplitMergedTaskSummary describes a secondary task merged into a combined AI split session.
type SplitMergedTaskSummary struct {
	ID            string     `json:"id"`
	Title         string     `json:"title"`
	Source        SourceKind `json:"source,omitempty"`
	SourceLabel   string     `json:"sourceLabel,omitempty"`
	SourceProject string     `json:"sourceProject,omitempty"`
}

// SubtaskSplitProposal holds an AI-generated split plan for a coarse task or product requirement.
type SubtaskSplitProposal struct {
	TaskID             string                         `json:"taskId"`
	Mode               string                         `json:"mode,omitempty"` // "requirement" | "steps"
	Items              []SubtaskSplitItem             `json:"items"`
	Rationale          string                         `json:"rationale,omitempty"`
	Warnings           []string                       `json:"warnings,omitempty"`
	Engine             string                         `json:"engine"`
	Station            string                         `json:"station,omitempty"`
	SubAgent           string                         `json:"subAgent,omitempty"`
	Model              string                         `json:"model,omitempty"`
	Effort             string                         `json:"effort,omitempty"`
	RepoPath           string                         `json:"repoPath,omitempty"`
	CodeInspected      bool                           `json:"codeInspected,omitempty"`
	InspectedRepos     []string                       `json:"inspectedRepos,omitempty"`
	SyncedCommentCount int                            `json:"syncedCommentCount,omitempty"`
	AutoRefFiles       []SplitRefFile                 `json:"autoRefFiles,omitempty"`
	ProjectRuleKey     string                         `json:"projectRuleKey,omitempty"`
	ProjectSplitRules  string                         `json:"projectSplitRules,omitempty"`
	HistoryMatchCount  int                            `json:"historyMatchCount,omitempty"`
	CanCreateYunxiao   bool                           `json:"canCreateYunxiao,omitempty"`
	YunxiaoOrgID       string                         `json:"yunxiaoOrgId,omitempty"`
	YunxiaoProjectID   string                         `json:"yunxiaoProjectId,omitempty"`
	YunxiaoProjectName string                         `json:"yunxiaoProjectName,omitempty"`
	YunxiaoProjects    []YunxiaoProjectOption         `json:"yunxiaoProjects,omitempty"`
	CurrentUserID      string                         `json:"currentUserId,omitempty"`
	CurrentUserName    string                         `json:"currentUserName,omitempty"`
	Members            []TaskMemberOption             `json:"members,omitempty"`
	WorkitemTypes      []YunxiaoWorkitemTypeOption    `json:"workitemTypes,omitempty"`
	DefaultTaskTypeID  string                         `json:"defaultTaskTypeId,omitempty"`
	DefaultReqTypeID   string                         `json:"defaultReqTypeId,omitempty"`
	DefaultBugTypeID   string                         `json:"defaultBugTypeId,omitempty"`
	Sprints            []YunxiaoSprintOption          `json:"sprints,omitempty"`
	DefaultSprintID    string                         `json:"defaultSprintId,omitempty"`
	Versions           []YunxiaoVersionOption         `json:"versions,omitempty"`
	SplitRoles          []SplitRoleConfig              `json:"splitRoles,omitempty"`
	SplitMemberProfiles []SplitMemberProfile           `json:"splitMemberProfiles"`
	SavedRoleAssignees  map[string]SplitRoleAssignee   `json:"savedRoleAssignees,omitempty"`
	MergedTasks         []SplitMergedTaskSummary       `json:"mergedTasks,omitempty"`
	RelatedSplitTasks   []SplitRelatedTaskHint         `json:"relatedSplitTasks,omitempty"`
	Clarification       *SplitClarificationReport      `json:"clarification,omitempty"`
}

// ApplyTaskSplitResult summarizes materialized local tasks and Yunxiao collaboration subtasks.
type ApplyTaskSplitResult struct {
	CreatedLocal   []Task             `json:"created"`
	SplitChildren  []SplitChildRecord `json:"splitChildren"`
	YunxiaoCreated int                `json:"yunxiaoCreated"`
	YunxiaoFailed  int                `json:"yunxiaoFailed"`
	Warnings       []string           `json:"warnings,omitempty"`
}

// SplitJobStatus describes the lifecycle of an asynchronous multi-task AI split job.
type SplitJobStatus string

const (
	SplitJobQueued    SplitJobStatus = "queued"
	SplitJobPreparing SplitJobStatus = "preparing"
	SplitJobAnalyzing SplitJobStatus = "analyzing"
	SplitJobReady     SplitJobStatus = "ready"
	SplitJobApplying  SplitJobStatus = "applying"
	SplitJobDone      SplitJobStatus = "done"
	SplitJobFailed    SplitJobStatus = "failed"
	SplitJobCancelled SplitJobStatus = "cancelled"
)

// SplitRoundSnapshot records one full completed split round for quick rollback/comparison in the split workbench.
type SplitRoundSnapshot struct {
	Round     int                   `json:"round"`
	Prompt    string                `json:"prompt,omitempty"`
	Proposal  *SubtaskSplitProposal `json:"proposal,omitempty"`
	Items     []SubtaskSplitItem    `json:"items,omitempty"`
	CreatedAt time.Time             `json:"createdAt"`
}

// SplitJob tracks a background/continuous AI split session for one task (shared across desktop & mobile).
type SplitJob struct {
	TaskID            string                `json:"taskId"`
	TaskSyncKey       string                `json:"taskSyncKey,omitempty"`
	OwnerHostID       string                `json:"ownerHostId,omitempty"`
	TaskTitle         string                `json:"taskTitle"`
	Source            SourceKind            `json:"source,omitempty"`
	SourceLabel       string                `json:"sourceLabel,omitempty"`
	SourceProject     string                `json:"sourceProject,omitempty"`
	Status            SplitJobStatus        `json:"status"`
	Stage             string                `json:"stage,omitempty"`
	Round             int                   `json:"round"`
	Mode              string                `json:"mode,omitempty"`
	Options           SplitProposalOptions  `json:"options"`
	Proposal          *SubtaskSplitProposal `json:"proposal,omitempty"`
	DraftItems        []SubtaskSplitItem    `json:"draftItems,omitempty"`
	History           []SplitRoundSnapshot  `json:"history,omitempty"`
	Files             []SplitRefFile        `json:"files,omitempty"`
	RemovedFilePaths  []string              `json:"removedFilePaths,omitempty"`
	ProjectRuleKey    string                   `json:"projectRuleKey,omitempty"`
	ProjectRulesDraft string                   `json:"projectRulesDraft,omitempty"`
	MergedTasks       []SplitMergedTaskSummary `json:"mergedTasks,omitempty"`
	ApplyResult       *ApplyTaskSplitResult    `json:"applyResult,omitempty"`
	Engine            string                `json:"engine,omitempty"`
	Error             string                `json:"error,omitempty"`
	Notice            string                `json:"notice,omitempty"`
	CreatedAt         time.Time             `json:"createdAt"`
	StartedAt         *time.Time            `json:"startedAt,omitempty"`
	UpdatedAt         time.Time             `json:"updatedAt"`
	FinishedAt        *time.Time            `json:"finishedAt,omitempty"`
	DeletedAt         *time.Time            `json:"deletedAt,omitempty"`
}

// SplitJobSummary is a compact progress projection pushed in real time via events & snapshots.
type SplitJobSummary struct {
	TaskID         string         `json:"taskId"`
	TaskSyncKey    string         `json:"taskSyncKey,omitempty"`
	OwnerHostID    string         `json:"ownerHostId,omitempty"`
	TaskTitle      string         `json:"taskTitle"`
	Source         SourceKind     `json:"source,omitempty"`
	SourceLabel    string         `json:"sourceLabel,omitempty"`
	SourceProject  string         `json:"sourceProject,omitempty"`
	Status         SplitJobStatus `json:"status"`
	Stage          string         `json:"stage,omitempty"`
	Round          int            `json:"round"`
	Mode           string         `json:"mode,omitempty"`
	ItemCount                  int                      `json:"itemCount"`
	ClarificationCount         int                      `json:"clarificationCount,omitempty"`
	BlockingClarificationCount int                      `json:"blockingClarificationCount,omitempty"`
	DraftHeld                  bool                     `json:"draftHeld,omitempty"`
	SelfOnly                   bool                     `json:"selfOnly,omitempty"`
	Engine         string         `json:"engine,omitempty"`
	Error          string         `json:"error,omitempty"`
	Notice         string         `json:"notice,omitempty"`
	YunxiaoCreated int                      `json:"yunxiaoCreated,omitempty"`
	YunxiaoFailed  int                      `json:"yunxiaoFailed,omitempty"`
	LocalCreated   int                      `json:"localCreated,omitempty"`
	MergedTasks    []SplitMergedTaskSummary `json:"mergedTasks,omitempty"`
	CreatedAt      time.Time      `json:"createdAt"`
	StartedAt      *time.Time     `json:"startedAt,omitempty"`
	UpdatedAt      time.Time      `json:"updatedAt"`
	FinishedAt     *time.Time     `json:"finishedAt,omitempty"`
}

// SplitJobDraftPatch saves client-side edits to a split job's draft items/config without launching a run.
type SplitJobDraftPatch struct {
	Mode              string               `json:"mode,omitempty"`
	Options           *SplitProposalOptions `json:"options,omitempty"`
	DraftItems        []SubtaskSplitItem   `json:"draftItems,omitempty"`
	HasDraftItems     bool                 `json:"hasDraftItems,omitempty"`
	Proposal          *SubtaskSplitProposal `json:"proposal,omitempty"`
	History           []SplitRoundSnapshot `json:"history,omitempty"`
	HasHistory        bool                 `json:"hasHistory,omitempty"`
	Files             []SplitRefFile       `json:"files,omitempty"`
	HasFiles          bool                 `json:"hasFiles,omitempty"`
	RemovedFilePaths  []string             `json:"removedFilePaths,omitempty"`
	ProjectRuleKey    string               `json:"projectRuleKey,omitempty"`
	ProjectRulesDraft string               `json:"projectRulesDraft,omitempty"`
	MergedTaskIDs     []string                  `json:"mergedTaskIds,omitempty"`
	HasMergedTaskIDs  bool                      `json:"hasMergedTaskIds,omitempty"`
	Clarification     *SplitClarificationReport `json:"clarification,omitempty"`
	HasClarification  bool                      `json:"hasClarification,omitempty"`
}

// BatchSplitStartResult reports the outcome of launching multiple split jobs at once.
type BatchSplitStartResult struct {
	Started []SplitJobSummary `json:"started"`
	Skipped []string          `json:"skipped,omitempty"`
	Errors  map[string]string `json:"errors,omitempty"`
}

// CheckpointAdvice gives a concise AI recommendation & risk assessment inside the checkpoint modal (#2).
type CheckpointAdvice struct {
	TaskID            string `json:"taskId"`
	CheckpointID      string `json:"checkpointId"`
	QuestionTitle     string `json:"questionTitle,omitempty"`
	QuestionPrompt    string `json:"questionPrompt,omitempty"`
	Summary           string `json:"summary"`
	RecommendedOption string `json:"recommendedOption,omitempty"`
	RiskLevel         string `json:"riskLevel"` // low | medium | high
	Consequence       string `json:"consequence"`
	AutoApproveSafe   bool   `json:"autoApproveSafe"`
	Engine            string `json:"engine"`
	GeneratedAt       string `json:"generatedAt"`
}

// DevOpsStatus tracks live Yunxiao Codeup MR and Flow pipeline progress attached to a task (#21).
type DevOpsStatus struct {
	RepoName       string    `json:"repoName,omitempty"`
	Branch         string    `json:"branch,omitempty"`
	MRID           string    `json:"mrId,omitempty"`
	MRTitle        string    `json:"mrTitle,omitempty"`
	MRStatus       string    `json:"mrStatus,omitempty"` // opened | merged | closed | none
	MRURL          string    `json:"mrUrl,omitempty"`
	PipelineID     string    `json:"pipelineId,omitempty"`
	PipelineName   string    `json:"pipelineName,omitempty"`
	PipelineStatus string    `json:"pipelineStatus,omitempty"` // running | success | fail | canceled | none
	PipelineURL    string    `json:"pipelineUrl,omitempty"`
	DeployEnv      string    `json:"deployEnv,omitempty"`
	FailureLogTail string    `json:"failureLogTail,omitempty"`
	CheckedAt      time.Time `json:"checkedAt"`
	Error          string    `json:"error,omitempty"`
}

// GlobalSearchHit represents one full-text match across tasks, comments, notices, files, and logs (#24).
type GlobalSearchHit struct {
	TaskID      string `json:"taskId"`
	Title       string `json:"title"`
	Status      string `json:"st"`
	SourceLabel string `json:"srcLbl"`
	MatchField  string `json:"matchField"` // 标题 | 描述 | 评论 | 来源通知 | 改动文件 | 终端日志
	Snippet     string `json:"snippet"`
	Score       int    `json:"score"`
	UpdatedAt   string `json:"updatedAt,omitempty"`
}

// WorktreeCleanupCandidate describes an isolated workspace/branch eligible for safe cleanup (#25).
type WorktreeCleanupCandidate struct {
	TaskID       string `json:"taskId"`
	TaskTitle    string `json:"taskTitle"`
	TaskStatus   string `json:"taskStatus"`
	Path         string `json:"path"`
	RepoPath     string `json:"repoPath,omitempty"`
	Branch       string `json:"branch,omitempty"`
	SizeBytes    int64  `json:"sizeBytes"`
	AgeDays      int    `json:"ageDays"`
	SafeToClean  bool   `json:"safeToClean"`
	UnsafeReason string `json:"unsafeReason,omitempty"`
}

// WorktreeCleanupResult summarizes freed disk space & removed worktrees (#25).
type WorktreeCleanupResult struct {
	CleanedPaths []string `json:"cleanedPaths"`
	SkippedPaths []string `json:"skippedPaths,omitempty"`
	FreedBytes   int64    `json:"freedBytes"`
	Summary      string   `json:"summary"`
}

// QuickCaptureDraft holds AI-extracted structured fields from a raw quick-capture note/error (#18).
type QuickCaptureDraft struct {
	Title       string   `json:"title"`
	Description string   `json:"description"`
	Due         string   `json:"due,omitempty"`
	Priority    int      `json:"priority"` // 0, 1, 3, 5
	Project     string   `json:"project,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	Engine      string   `json:"engine"`
}

// AutomationTemplate is a one-click ready-to-enable automation preset (#10).
type AutomationTemplate struct {
	ID           string                 `json:"id"`
	Name         string                 `json:"name"`
	Category     string                 `json:"category"`
	Description  string                 `json:"description"`
	TriggerType  string                 `json:"triggerType"`
	CronExpr     string                 `json:"cronExpr,omitempty"`
	IntervalMin  int                    `json:"intervalMin,omitempty"`
	Prompt       string                 `json:"prompt"`
	CallbackHint string                 `json:"callbackHint,omitempty"`
	Rule         AutomationRule         `json:"rule"`
}

// BatchCloseItemRequest specifies per-task close/transition parameters inside a batch close operation (#7).
type BatchCloseItemRequest struct {
	TaskID         string `json:"taskId"`
	Note           string `json:"note"`
	SyncRemote     bool   `json:"syncRemote"`
	TargetStatusID string `json:"targetStatusId,omitempty"`
	TargetStatus   string `json:"targetStatus,omitempty"`
	Action         string `json:"action,omitempty"` // close | archive
}

// BatchCloseRequest submits multiple review/active tasks for unified closure (#7).
type BatchCloseRequest struct {
	Items []BatchCloseItemRequest `json:"items"`
}

// BatchCloseItemResult reports the per-task outcome of BatchCloseTasks (#7).
type BatchCloseItemResult struct {
	TaskID string `json:"taskId"`
	Title  string `json:"title,omitempty"`
	OK     bool   `json:"ok"`
	Error  string `json:"error,omitempty"`
}

// BatchCloseResult aggregates batch closure outcomes (#7).
type BatchCloseResult struct {
	Succeeded int                    `json:"succeeded"`
	Failed    int                    `json:"failed"`
	Results   []BatchCloseItemResult `json:"results"`
}

// ReleaseStage represents a task's orthogonal production-release lifecycle state.
type ReleaseStage string

const (
	ReleaseStageNone         ReleaseStage = ""
	ReleaseStagePendingProd  ReleaseStage = "pending_prod"
	ReleaseStageReleasedProd ReleaseStage = "released_prod"
)

// ReleaseRepoEntry snapshots one Git repository/service participating in a task's production release.
type ReleaseRepoEntry struct {
	Name            string   `json:"name"`
	Dir             string   `json:"dir,omitempty"`
	RepoCanonicalID string   `json:"repoCanonicalId,omitempty"`
	Branch          string   `json:"branch,omitempty"`
	Commit        string   `json:"commit,omitempty"`
	Commits       []string `json:"commits,omitempty"` // All commit SHAs covered by this entry (e.g. multi-commit adopted collab item)
	MRID          string   `json:"mrId,omitempty"`
	MRURL         string   `json:"mrUrl,omitempty"`
	Files         []string `json:"files,omitempty"`
	CurrentBranch string   `json:"currentBranch,omitempty"`
	CurrentHead   string   `json:"currentHead,omitempty"`
	AheadCommits    int      `json:"aheadCommits,omitempty"`
	BehindOrigin    int      `json:"behindOrigin,omitempty"`
	DriftWarning    string   `json:"driftWarning,omitempty"`
	RemoteUnmapped  bool     `json:"remoteUnmapped,omitempty"`
}

// ReleaseCustomChange represents any flexible non-code release change (Kafka, Elasticsearch, Redis, K8s, Cron, etc.).
type ReleaseCustomChange struct {
	Category string `json:"category"`
	Detail   string `json:"detail"`
}

// ReleaseRecord stores a task's structured production release manifest and lifecycle state.
// It is orthogonal to Task.Status so AI sessions can be cleanly closed after test verification
// while retaining full production release tracking (two-stage, direct-to-prod, or manual).
type ReleaseRecord struct {
	Stage         ReleaseStage          `json:"stage,omitempty"` // "" | pending_prod | released_prod
	Blocked         bool                  `json:"blocked,omitempty"`
	BlockedReason   string                `json:"blockedReason,omitempty"`
	BlockOverridden bool                  `json:"blockOverridden,omitempty"`
	Batch         string                `json:"batch,omitempty"`
	DirectProd    bool                  `json:"directProd,omitempty"`
	ManualEntry       bool                  `json:"manualEntry,omitempty"`
	Collaborative     bool                  `json:"collaborative,omitempty"`
	Contributor       string                `json:"contributor,omitempty"`
	CollabCandidateID string                `json:"collabCandidateId,omitempty"`
	DeployMode        string                   `json:"deployMode,omitempty"` // "" | verify | deploy | rollback
	Repos             []ReleaseRepoEntry       `json:"repos,omitempty"`
	Files             []string                 `json:"files,omitempty"`
	Configs           []string                 `json:"configs,omitempty"`
	Migrations        []string                 `json:"migrations,omitempty"`
	CustomChanges     []ReleaseCustomChange    `json:"customChanges,omitempty"`
	Dependencies      []string                 `json:"dependencies,omitempty"`
	VerifyPoints      []string                 `json:"verifyPoints,omitempty"`
	Notes             string                   `json:"notes,omitempty"`
	UserEdited        bool                     `json:"userEdited,omitempty"`
	VerifiedByUser    bool                     `json:"verifiedByUser,omitempty"`
	Refining          bool                     `json:"refining,omitempty"`
	ExtractSource     string                   `json:"extractSource,omitempty"` // ai:<engine> | rules | manual | collab
	ExtractWarnings   []string                 `json:"extractWarnings,omitempty"`
	SourceTaskIDs     []string                 `json:"sourceTaskIds,omitempty"` // For a dispatched prod-deploy/verify/rollback task: linked pending_prod task IDs
	VerifyTaskID      string                   `json:"verifyTaskId,omitempty"`  // Linked verify task ID (on deploy task, re-verify round, or verified source item)
	VerifyRound       int                      `json:"verifyRound,omitempty"`   // Verification round counter (1, 2, 3...)
	VerifyStatus      string                   `json:"verifyStatus,omitempty"`  // "" | passed | issues | promoted
	VerifiedSummary   string                   `json:"verifiedSummary,omitempty"`
	VerifiedAt        *time.Time               `json:"verifiedAt,omitempty"`
	DeployTaskID      string                   `json:"deployTaskId,omitempty"` // Linked prod-deploy task spawned from this verify task
	PipelineSteps     []ReleasePipelineStep    `json:"pipelineSteps,omitempty"`
	VerifyChecklist   []ReleaseVerifyCheckItem `json:"verifyChecklist,omitempty"`
	RollbackPlan      []ReleaseRollbackEntry   `json:"rollbackPlan,omitempty"`
	RollbackTaskID    string                   `json:"rollbackTaskId,omitempty"`
	RollbackOfTaskID  string                   `json:"rollbackOfTaskId,omitempty"`
	ResumeFromStepID  string                   `json:"resumeFromStepId,omitempty"`
	GateHighRisk      bool                     `json:"gateHighRisk,omitempty"`
	EstTotalSec       int                      `json:"estTotalSec,omitempty"`
	EstRemainingSec   int                      `json:"estRemainingSec,omitempty"`
	OverdueStepID     string                   `json:"overdueStepId,omitempty"`
	StagedAt          *time.Time               `json:"stagedAt,omitempty"`
	ReleasedAt        *time.Time               `json:"releasedAt,omitempty"`
	ReleaseTag        string                   `json:"releaseTag,omitempty"`
	UpdatedAt         time.Time                `json:"updatedAt,omitempty"`
}

// ReleasePipelineStep represents one concrete visual execution step inside a production deploy/rollback run.
type ReleasePipelineStep struct {
	ID             string     `json:"id"`
	Kind           string     `json:"kind"` // preflight | migration | config | custom | service | verify | rollback
	Title          string     `json:"title"`
	Repo           string     `json:"repo,omitempty"`
	Branch         string     `json:"branch,omitempty"`
	Commit         string     `json:"commit,omitempty"`
	Detail         string     `json:"detail,omitempty"`
	Status         string     `json:"status"` // pending | waiting_gate | running | done | failed | skipped
	RequiresGate   bool       `json:"requiresGate,omitempty"`
	GateApproved   bool       `json:"gateApproved,omitempty"`
	EstDurationSec int        `json:"estDurationSec,omitempty"`
	EstFromHistory bool       `json:"estFromHistory,omitempty"`
	StartedAt      *time.Time `json:"startedAt,omitempty"`
	FinishedAt     *time.Time `json:"finishedAt,omitempty"`
	ActualSec      int        `json:"actualSec,omitempty"`
	Message        string     `json:"message,omitempty"`
	Source         string     `json:"source,omitempty"` // plan | screen | manual
}

// ReleaseVerifyCheckItem is a checkable post-deploy regression/verification item.
type ReleaseVerifyCheckItem struct {
	ID        string     `json:"id"`
	Text      string     `json:"text"`
	Category  string     `json:"category,omitempty"` // auto_readonly | manual_write
	Status    string     `json:"status,omitempty"`   // pending | passed | failed | skipped_manual
	Checked   bool       `json:"checked,omitempty"`
	Evidence  string     `json:"evidence,omitempty"`
	CheckedAt *time.Time `json:"checkedAt,omitempty"`
}

// ReleaseRollbackEntry captures the pre-deploy production baseline for one service or config so rollback can run in reverse order.
type ReleaseRollbackEntry struct {
	Kind            string `json:"kind"` // service | config | migration | custom
	Name            string `json:"name"`
	Branch          string `json:"branch,omitempty"`
	PrevCommit      string `json:"prevCommit,omitempty"`
	NewCommit       string `json:"newCommit,omitempty"`
	PrevImage       string `json:"prevImage,omitempty"`
	PrevPipelineRun string `json:"prevPipelineRun,omitempty"`
	PrevConfigVer   string `json:"prevConfigVer,omitempty"`
	BaselineSource  string `json:"baselineSource,omitempty"` // live_snapshot | release_history | manual | unknown
	Detail          string `json:"detail,omitempty"`
}

// ReleaseDriftItem reports commits landed on a repository branch after verification/staging.
type ReleaseDriftItem struct {
	Repo           string   `json:"repo"`
	Branch         string   `json:"branch,omitempty"`
	VerifiedCommit string   `json:"verifiedCommit,omitempty"`
	LiveCommit     string   `json:"liveCommit,omitempty"`
	AheadCount     int      `json:"aheadCount,omitempty"`
	NewCommits     []string `json:"newCommits,omitempty"`
	Warning        string   `json:"warning,omitempty"`
}

// ReleaseStepDurationStat persists historical median step execution times for dynamic ETA estimation.
type ReleaseStepDurationStat struct {
	Key        string `json:"key"`
	SamplesSec []int  `json:"samplesSec"`
	MedianSec  int    `json:"medianSec"`
}

// ReleaseOverlapHint warns when another pending/newer task modified overlapping files or configs.
type ReleaseOverlapHint struct {
	OtherTaskID    string   `json:"otherTaskId"`
	OtherTaskTitle string   `json:"otherTaskTitle"`
	OtherStage     string   `json:"otherStage,omitempty"`
	OtherBlocked   bool     `json:"otherBlocked,omitempty"`
	Repo           string   `json:"repo,omitempty"`
	SharedFiles    []string `json:"sharedFiles,omitempty"`
	SharedConfigs  []string `json:"sharedConfigs,omitempty"`
	NewerThanSelf  bool     `json:"newerThanSelf,omitempty"`
}

// ReleaseOriginRef identifies an original TODO / external ticket that this release item fulfills.
type ReleaseOriginRef struct {
	TaskID      string `json:"taskId,omitempty"`
	Title       string `json:"title"`
	Source      string `json:"source,omitempty"`
	SourceLabel string `json:"sourceLabel,omitempty"`
	ExternalID  string `json:"externalId,omitempty"`
	SourceURL   string `json:"sourceUrl,omitempty"`
	Requester   string `json:"requester,omitempty"`
	Done        bool   `json:"done,omitempty"`
}

// ReleaseItemView enriches a task's ReleaseRecord with live Git freshness, original TODO provenance, and overlap diagnostics.
type ReleaseItemView struct {
	TaskID          string               `json:"taskId"`
	Title           string               `json:"title"`
	TaskStatus      TaskStatus           `json:"taskStatus"`
	Source          SourceKind           `json:"source"`
	SourceLabel     string               `json:"sourceLabel,omitempty"`
	ExternalID      string               `json:"externalId,omitempty"`
	SourceURL       string               `json:"sourceUrl,omitempty"`
	SourceRequester string               `json:"sourceRequester,omitempty"`
	Description     string               `json:"description,omitempty"`
	FullSummary     string               `json:"fullSummary,omitempty"`
	Origins         []ReleaseOriginRef   `json:"origins,omitempty"`
	Subtasks        []BatchSubtask       `json:"subtasks,omitempty"`
	Release         ReleaseRecord        `json:"release"`
	Overlaps        []ReleaseOverlapHint `json:"overlaps,omitempty"`
	StaleCommits    int                  `json:"staleCommits,omitempty"`
	HasWorktree     bool                 `json:"hasWorktree,omitempty"`
	OwnerHostID     string               `json:"ownerHostId,omitempty"`
	OwnerHostName   string               `json:"ownerHostName,omitempty"`
	Summary         string               `json:"summary,omitempty"`
}

// ReleaseVersionArchive stores the consolidated release conclusion and audit record archived under a version/batch.
type ReleaseVersionArchive struct {
	Version    string     `json:"version"`
	Conclusion string     `json:"conclusion"`
	Repos      []string   `json:"repos,omitempty"`
	TaskIDs    []string   `json:"taskIds,omitempty"`
	TaskTitles []string   `json:"taskTitles,omitempty"`
	TaskCount  int        `json:"taskCount"`
	ReleasedAt time.Time  `json:"releasedAt"`
	UpdatedAt  time.Time  `json:"updatedAt"`
	DeletedAt  *time.Time `json:"deletedAt,omitempty"`
}

// ReleasePipelineRunView summarizes an active or recent verify/deploy/rollback pipeline run linked to pending releases.
type ReleasePipelineRunView struct {
	TaskID              string                   `json:"taskId"`
	Title               string                   `json:"title"`
	DeployMode          string                   `json:"deployMode"` // verify | deploy | rollback
	TaskStatus          TaskStatus               `json:"taskStatus"`
	Phase               string                   `json:"phase,omitempty"`
	Batch               string                   `json:"batch,omitempty"`
	VerifyRound         int                      `json:"verifyRound,omitempty"`
	VerifyStatus        string                   `json:"verifyStatus,omitempty"` // running | review | passed | issues | promoted | done | failed
	VerifyTaskID        string                   `json:"verifyTaskId,omitempty"`
	DeployTaskID        string                   `json:"deployTaskId,omitempty"`
	RollbackTaskID      string                   `json:"rollbackTaskId,omitempty"`
	RollbackOfTaskID    string                   `json:"rollbackOfTaskId,omitempty"`
	SourceTaskIDs       []string                 `json:"sourceTaskIds,omitempty"`
	TotalSourceCount    int                      `json:"totalSourceCount"`
	PendingSourceCount  int                      `json:"pendingSourceCount"`
	VerifiedSourceCount int                      `json:"verifiedSourceCount"`
	PipelineSteps       []ReleasePipelineStep    `json:"pipelineSteps,omitempty"`
	VerifyChecklist     []ReleaseVerifyCheckItem `json:"verifyChecklist,omitempty"`
	RollbackPlan        []ReleaseRollbackEntry   `json:"rollbackPlan,omitempty"`
	CompletedSteps      int                      `json:"completedSteps,omitempty"`
	TotalSteps          int                      `json:"totalSteps,omitempty"`
	EstTotalSec         int                      `json:"estTotalSec,omitempty"`
	EstRemainingSec     int                      `json:"estRemainingSec,omitempty"`
	OverdueStepID       string                   `json:"overdueStepId,omitempty"`
	WaitingGateStepID   string                   `json:"waitingGateStepId,omitempty"`
	GateHighRisk        bool                     `json:"gateHighRisk,omitempty"`
	Summary             string                   `json:"summary,omitempty"`
	FullSummary         string                   `json:"fullSummary,omitempty"`
	UpdatedAt           time.Time                `json:"updatedAt"`
}

// ReleaseCenterView is the complete payload rendered by the Release Center panel and MCP tools.
type ReleaseCenterView struct {
	Pending         []ReleaseItemView        `json:"pending"`
	Released        []ReleaseItemView        `json:"released"`
	PendingCount    int                      `json:"pendingCount"`
	BlockedCount    int                      `json:"blockedCount"`
	ReleasedCount   int                      `json:"releasedCount"`
	Batches         []string                 `json:"batches,omitempty"`
	VersionArchives []ReleaseVersionArchive  `json:"versionArchives,omitempty"`
	Pipelines       []ReleasePipelineRunView `json:"pipelines,omitempty"`
	CheckedAt       time.Time                `json:"checkedAt"`
}

// ReleaseRepoPlan aggregates the reconciled final deployment plan for one repository/service.
type ReleaseRepoPlan struct {
	Repo          string                `json:"repo"`
	Branch        string                `json:"branch,omitempty"`
	LatestCommit  string                `json:"latestCommit,omitempty"`
	MRs           []string              `json:"mrs,omitempty"`
	TaskTitles    []string              `json:"taskTitles,omitempty"`
	OriginLabels  []string              `json:"originLabels,omitempty"`
	Configs       []string              `json:"configs,omitempty"`
	Migrations    []string              `json:"migrations,omitempty"`
	CustomChanges []ReleaseCustomChange `json:"customChanges,omitempty"`
	Dependencies  []string              `json:"dependencies,omitempty"`
	StaleCommits  int                   `json:"staleCommits,omitempty"`
	CouplingRisks []string              `json:"couplingRisks,omitempty"`
}

// ReleaseAnalysisResult holds the unified AI (or deterministic fallback) synthesis for a release scope.
type ReleaseAnalysisResult struct {
	ScopeLabel           string            `json:"scopeLabel"`
	SelectedTaskIDs      []string          `json:"selectedTaskIds"`
	UnselectedCoupledIDs []string          `json:"unselectedCoupledIds,omitempty"`
	Summary              string            `json:"summary"`
	Warnings             []string          `json:"warnings,omitempty"`
	ConfigDecisions      []string          `json:"configDecisions,omitempty"`
	RepoPlans            []ReleaseRepoPlan `json:"repoPlans,omitempty"`
	MigrationOrder       []string          `json:"migrationOrder,omitempty"`
	VerifyChecklist      []string          `json:"verifyChecklist,omitempty"`
	TechMarkdown         string            `json:"techMarkdown"`
	AnnouncementMarkdown string            `json:"announcementMarkdown"`
	Engine               string            `json:"engine"`
	Fallback             bool              `json:"fallback,omitempty"`
	ErrorDetail          string            `json:"errorDetail,omitempty"`
	GeneratedAt          time.Time         `json:"generatedAt"`
}

// SaveReleaseManifestRequest creates or updates a task's ReleaseRecord (or creates a manual release entry).
type SaveReleaseManifestRequest struct {
	TaskID        string                `json:"taskId,omitempty"`
	Title         string                `json:"title,omitempty"` // Required when creating a manual standalone release entry (TaskID == "")
	Stage         ReleaseStage          `json:"stage,omitempty"`
	Batch         string                `json:"batch,omitempty"`
	DirectProd    bool                  `json:"directProd,omitempty"`
	Repos         []ReleaseRepoEntry    `json:"repos,omitempty"`
	Configs       []string              `json:"configs,omitempty"`
	Migrations    []string              `json:"migrations,omitempty"`
	CustomChanges []ReleaseCustomChange `json:"customChanges,omitempty"`
	Dependencies  []string              `json:"dependencies,omitempty"`
	VerifyPoints  []string              `json:"verifyPoints,omitempty"`
	Notes         string                `json:"notes,omitempty"`
	Contributor   string                `json:"contributor,omitempty"`
	Collaborative bool                  `json:"collaborative,omitempty"`
	ReleaseTag    string                `json:"releaseTag,omitempty"`
	AutoExtract   bool                  `json:"autoExtract,omitempty"`
	ForceAI       bool                  `json:"forceAi,omitempty"`      // true = require AI extraction; fail instead of falling back to local rules
	AIEngine      string                `json:"aiEngine,omitempty"`     // "" / "auto" or specific station/engine key (cloud_ai, api, custom:<id>, claude, codex, cursor, deepseek_harness, agy)
	StrictEngine  bool                  `json:"strictEngine,omitempty"` // true = only use AIEngine without falling back to other engines
	ConfirmOnly   bool                  `json:"confirmOnly,omitempty"`
}

// ReleaseCollabCandidate represents a colleague's or otherwise uncaptured change automatically discovered
// from Git branch diffs, Yunxiao merged MRs, or Yunxiao team accepted work items.
type ReleaseCollabCandidate struct {
	ID            string                `json:"id"`
	Source        string                `json:"source"`      // "git" | "yunxiao_mr" | "yunxiao_workitem"
	SourceLabel   string                `json:"sourceLabel"` // e.g. "Git 未登记提交" | "云效已合并 MR" | "云效已验收待发"
	Contributor   string                `json:"contributor,omitempty"`
	Title         string                `json:"title"`
	Summary       string                `json:"summary,omitempty"`
	ExternalID    string                `json:"externalId,omitempty"`
	SourceURL     string                `json:"sourceUrl,omitempty"`
	RepoName      string                `json:"repoName,omitempty"`
	RepoDir       string                `json:"repoDir,omitempty"`
	Branch        string                `json:"branch,omitempty"`
	MRID          string                `json:"mrId,omitempty"`
	MRURL         string                `json:"mrUrl,omitempty"`
	Commits       []string              `json:"commits,omitempty"`
	Files         []string              `json:"files,omitempty"`
	Configs       []string              `json:"configs,omitempty"`
	Migrations    []string              `json:"migrations,omitempty"`
	CustomChanges []ReleaseCustomChange `json:"customChanges,omitempty"`
	DetectedAt    time.Time             `json:"detectedAt"`
	Reason        string                `json:"reason,omitempty"`
	IsColleague   bool                  `json:"isColleague"`
}

// ReleaseCollabScanResult is returned by ScanReleaseCollab for the Release Center collaborative discovery radar.
type ReleaseCollabScanResult struct {
	Candidates     []ReleaseCollabCandidate `json:"candidates"`
	ScannedRepos   int                      `json:"scannedRepos"`
	ScannedSources []string                 `json:"scannedSources,omitempty"`
	Warnings       []string                 `json:"warnings,omitempty"`
	ScannedAt      time.Time                `json:"scannedAt"`
}

// ParseReleaseCollabTextRequest parses a pasted colleague release message/ticket/MR description or dropped Markdown file into a structured manifest draft.
type ParseReleaseCollabTextRequest struct {
	Text         string `json:"text"`
	FilePath     string `json:"filePath,omitempty"`
	FileName     string `json:"fileName,omitempty"`
	ForceAI      bool   `json:"forceAi,omitempty"`
	AIEngine     string `json:"aiEngine,omitempty"`
	StrictEngine bool   `json:"strictEngine,omitempty"`
}

// ParseReleaseCollabTextResult holds the extracted structured manifest fields ready to populate the Release Manifest modal.
type ParseReleaseCollabTextResult struct {
	Title         string                `json:"title"`
	Contributor   string                `json:"contributor,omitempty"`
	Batch         string                `json:"batch,omitempty"`
	Repos         []ReleaseRepoEntry    `json:"repos,omitempty"`
	Configs       []string              `json:"configs,omitempty"`
	Migrations    []string              `json:"migrations,omitempty"`
	CustomChanges []ReleaseCustomChange `json:"customChanges,omitempty"`
	Dependencies  []string              `json:"dependencies,omitempty"`
	VerifyPoints  []string              `json:"verifyPoints,omitempty"`
	Notes         string                `json:"notes,omitempty"`
	Engine        string                `json:"engine"`
	Fallback      bool                  `json:"fallback,omitempty"`
	FileName      string                `json:"fileName,omitempty"`
	SourceText    string                `json:"sourceText,omitempty"`
}

// MarkReleasedRequest marks one or more pending_prod tasks as released_prod (or reverts them back to pending_prod).
type MarkReleasedRequest struct {
	TaskIDs           []string `json:"taskIds"`
	ReleaseTag        string   `json:"releaseTag,omitempty"`
	Batch             string   `json:"batch,omitempty"`
	Notes             string   `json:"notes,omitempty"`
	ArchiveToVersion  bool     `json:"archiveToVersion,omitempty"`  // true = archive consolidated release conclusion under Batch version
	ArchiveConclusion string   `json:"archiveConclusion,omitempty"` // consolidated release conclusion text for the version archive
	Revert            bool     `json:"revert,omitempty"`            // true = revert released_prod -> pending_prod
	Remove            bool     `json:"remove,omitempty"`            // true = clear release tracking (stage = "")
}

// UpdateReleaseBatchRequest batch-updates the release version/batch label on one or more tracked release items.
type UpdateReleaseBatchRequest struct {
	TaskIDs []string `json:"taskIds"`
	Batch   string   `json:"batch"` // empty string clears the version/batch
}

// SaveReleaseVersionArchiveRequest creates or updates the consolidated release conclusion archived under a version.
type SaveReleaseVersionArchiveRequest struct {
	Version    string   `json:"version"`
	Conclusion string   `json:"conclusion"`
	TaskIDs    []string `json:"taskIds,omitempty"`
	TaskTitles []string `json:"taskTitles,omitempty"`
	Repos      []string `json:"repos,omitempty"`
}

// CreateReleaseDeployTaskRequest creates a new StarHelm task pre-loaded with the reconciled release plan
// so the user can dispatch an agent to verify or execute production deployment.
type CreateReleaseDeployTaskRequest struct {
	TaskIDs          []string `json:"taskIds,omitempty"` // empty = all non-blocked pending_prod tasks ("整体发布")
	Mode             string   `json:"mode,omitempty"`    // "verify" | "deploy"
	Batch            string   `json:"batch,omitempty"`
	RepoPath         string   `json:"repoPath,omitempty"`
	UseAI            *bool    `json:"useAi,omitempty"`
	FromVerifyTaskID string   `json:"fromVerifyTaskId,omitempty"` // Inherit verified conclusion & latest manifests from this verify task
	VerifyConclusion string   `json:"verifyConclusion,omitempty"` // Optional user-edited summary/notes from verification
	SyncVerified     *bool                  `json:"syncVerified,omitempty"`     // Sync git snapshots & mark linked sources verified before generating deploy plan (default true when FromVerifyTaskID != "" & Mode == "deploy")
	GateHighRisk     *bool                  `json:"gateHighRisk,omitempty"`     // Pause for user confirmation before SQL/config steps
	PlanOverride     *ReleaseAnalysisResult `json:"planOverride,omitempty"`     // Reuse reviewed AI release analysis plan directly when dispatching from analysis modal
}

// SyncReleaseVerifyRequest synchronizes a verify task's conclusion & latest git state back to source release items,
// and optionally chains directly into a linked production deploy task or next re-verify round.
type SyncReleaseVerifyRequest struct {
	VerifyTaskID        string   `json:"verifyTaskId"`
	Outcome             string   `json:"outcome,omitempty"`             // "passed" (default) | "issues"
	Conclusion          string   `json:"conclusion,omitempty"`          // Optional edited conclusion; defaults to verify task summary
	SourceTaskIDs       []string `json:"sourceTaskIds,omitempty"`       // Optional subset of linked pending_prod IDs; empty = all linked pending_prod
	RefreshGitSnapshots *bool    `json:"refreshGitSnapshots,omitempty"` // Default true for outcome=passed
	MarkSourcesVerified *bool    `json:"markSourcesVerified,omitempty"` // Default true for outcome=passed
	CloseVerifyTask     *bool    `json:"closeVerifyTask,omitempty"`     // Default true when review -> done
	CreateDeployTask    bool     `json:"createDeployTask,omitempty"`    // Promote directly to linked production deploy task
	CreateReverifyTask  bool     `json:"createReverifyTask,omitempty"`  // Start round N+1 re-verify task carrying previous findings
	GateHighRisk        *bool    `json:"gateHighRisk,omitempty"`        // Arm SQL/config high-risk confirmation gates on spawned deploy task
	Batch               string   `json:"batch,omitempty"`
	RepoPath            string   `json:"repoPath,omitempty"`
	UseAI               *bool    `json:"useAi,omitempty"`
}

// SyncReleaseVerifyResult reports what was synchronized and any next-stage task spawned by the pipeline.
type SyncReleaseVerifyResult struct {
	VerifyTask         *Task                  `json:"verifyTask,omitempty"`
	SyncedCount        int                    `json:"syncedCount"`
	RefreshedRepoCount int                    `json:"refreshedRepoCount"`
	NextTask           *Task                  `json:"nextTask,omitempty"`
	Plan               *ReleaseAnalysisResult `json:"plan,omitempty"`
	Conclusion         string                 `json:"conclusion,omitempty"`
}

// CheckReleaseDriftRequest checks whether target branches received new commits after staging/verification.
type CheckReleaseDriftRequest struct {
	TaskIDs      []string `json:"taskIds,omitempty"`
	VerifyTaskID string   `json:"verifyTaskId,omitempty"`
	FetchRemote  bool     `json:"fetchRemote,omitempty"`
}

// CheckReleaseDriftResult reports live pre-flight drift findings across target repositories.
type CheckReleaseDriftResult struct {
	HasDrift     bool               `json:"hasDrift"`
	Items        []ReleaseDriftItem `json:"items,omitempty"`
	CheckedCount int                `json:"checkedCount"`
	SkippedRepos []string           `json:"skippedRepos,omitempty"`
	CheckedAt    time.Time          `json:"checkedAt"`
}

// UpdateReleaseStepRequest updates a pipeline step status, approves a high-risk gate, or toggles a verification checklist item.
type UpdateReleaseStepRequest struct {
	TaskID       string `json:"taskId"`
	StepID       string `json:"stepId,omitempty"`
	Status       string `json:"status,omitempty"` // pending | waiting_gate | running | done | failed | skipped
	ApproveGate  bool   `json:"approveGate,omitempty"`
	Message      string `json:"message,omitempty"`
	CheckID      string `json:"checkId,omitempty"`
	Checked      *bool  `json:"checked,omitempty"`
	Evidence     string `json:"evidence,omitempty"`
	NotifyAgent  *bool  `json:"notifyAgent,omitempty"` // Default true for ApproveGate: steer running agent to proceed
}

// ResumeReleaseDeployRequest creates or resumes a production deploy task from a failed/incomplete step, skipping already-completed steps.
type ResumeReleaseDeployRequest struct {
	DeployTaskID string `json:"deployTaskId"`
	FromStepID   string `json:"fromStepId,omitempty"` // empty = first failed/pending/running step
	Notes        string `json:"notes,omitempty"`
}

// CreateReleaseRollbackRequest creates a rollback task in reverse deployment order using the saved rollback snapshot.
type CreateReleaseRollbackRequest struct {
	DeployTaskID       string   `json:"deployTaskId"`
	Reason             string   `json:"reason,omitempty"`
	IncludeRepos       []string `json:"includeRepos,omitempty"`       // empty = all recorded rollback entries unless HasRepoFilter is true
	HasRepoFilter      bool     `json:"hasRepoFilter,omitempty"`      // true when UI explicitly selected a subset (prevents empty IncludeRepos from silently rolling back all services)
	IncludeConfig      *bool    `json:"includeConfig,omitempty"`      // default true
	GateBeforeRollback *bool    `json:"gateBeforeRollback,omitempty"` // default true: require manual confirmation of live baseline before rollback
}

// RunReleaseAutoRegressionRequest triggers read-only automated production regression for unchecked checklist items.
type RunReleaseAutoRegressionRequest struct {
	DeployTaskID string   `json:"deployTaskId"`
	CheckIDs     []string `json:"checkIds,omitempty"`   // empty = all unchecked auto_readonly items
	SendToLive   *bool    `json:"sendToLive,omitempty"` // default true: inject into live/resumable deploy session if available
}

// RunReleaseAutoRegressionResult reports how auto-regression was dispatched.
type RunReleaseAutoRegressionResult struct {
	Mode          string `json:"mode"` // sent | created
	TaskID        string `json:"taskId"`
	Task          *Task  `json:"task,omitempty"`
	TargetCount   int    `json:"targetCount"`
	ManualSkipped int    `json:"manualSkipped"`
	Message       string `json:"message,omitempty"`
}
