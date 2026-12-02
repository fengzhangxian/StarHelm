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
)

// StationID identifies one of the built-in agent engines or a user-defined custom station ("custom:<id>").
type StationID string

const (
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
	ID         string    `json:"id"`
	TaskID     string    `json:"taskId"`
	RunID      string    `json:"runId"`
	Kind       string    `json:"kind"` // question | permission | high_risk | failure
	Title      string    `json:"title"`
	Prompt     string    `json:"prompt"`
	Command    string    `json:"command,omitempty"`
	Options    []string  `json:"options,omitempty"`
	HighRisk   bool      `json:"highRisk"`
	CreatedAt  time.Time `json:"createdAt"`
	ResolvedAt *time.Time `json:"resolvedAt,omitempty"`
	Resolution string    `json:"resolution,omitempty"`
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
	ID        string    `json:"id"`
	TaskID    string    `json:"taskId"`
	Name      string    `json:"name"`
	StoredPath string   `json:"storedPath"`
	SizeBytes int64     `json:"sizeBytes"`
	MimeType  string    `json:"mimeType,omitempty"`
	Delivered bool      `json:"delivered"`
	CreatedAt time.Time `json:"createdAt"`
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
	Assignee     string   `json:"assignee,omitempty"`
	AssigneeID   string   `json:"assigneeId,omitempty"`
	StatusID     string   `json:"statusId,omitempty"`
	StatusName   string   `json:"statusName,omitempty"`
	Progress     int      `json:"progress,omitempty"`
	HasProgress  bool     `json:"hasProgress,omitempty"`
}

// Task is the unified card record persisted in SQLite (§4.2–§4.8).
type Task struct {
	ID                   string          `json:"id"`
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
	SourceChanged        bool            `json:"sourceChanged"`
	SourceUpdateMsg      string          `json:"sourceUpdateMsg,omitempty"`
	DismissedSourceSig   string          `json:"dismissedSourceSig,omitempty"`
	DingTalkAnchor       string          `json:"dingTalkAnchor,omitempty"`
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

	Status           TaskStatus      `json:"st"`
	Pinned           bool            `json:"pinned,omitempty"`
	ManuallyArchived bool            `json:"manuallyArchived,omitempty"`
	QueueOrder       int             `json:"queueOrder"`
	StationID       StationID       `json:"bay,omitempty"`
	StationName     string          `json:"bayName,omitempty"`
	ActiveRunID     string          `json:"activeRunId,omitempty"`
	SessionID       string          `json:"sessionId,omitempty"`
	OrcaPaneKey     string          `json:"orcaPaneKey,omitempty"`
	OrcaSessionID   string          `json:"orcaSessionId,omitempty"`
	OrcaWorktreeID  string          `json:"orcaWorktreeId,omitempty"`
	OrcaResumeCmd   string          `json:"orcaResumeCmd,omitempty"`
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
	Subtasks        []BatchSubtask  `json:"subtasks,omitempty"`
	ParentBatchID   string          `json:"parentBatchId,omitempty"`

	// Hydrated views (loaded alongside Task for UI snapshots)
	Steps            []StepEvent `json:"steps,omitempty"`
	Attachments      []Attachment `json:"attachments,omitempty"`
	ActiveCheckpoint *Checkpoint  `json:"activeCheckpoint,omitempty"`
	LiveScreen       string       `json:"liveScreen,omitempty"`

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
	DefaultModel   string         `json:"defaultModel,omitempty"`
	DefaultEffort  string         `json:"defaultEffort,omitempty"`  // "" | low | medium | high | xhigh | max
	DefaultMode    PermissionMode `json:"defaultMode,omitempty"`    // "" | autonomous_local | editable | readonly
	DefaultSandbox string         `json:"defaultSandbox,omitempty"` // "" | on | off
	LaunchMode     string         `json:"launchMode,omitempty"`     // codex: cli|desktop; cursor: headless|acp; deepseek_harness: acp|headless|custom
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

// StationProbe reports live detected status of an agent engine (§4.1 / J1-J2).
type StationProbe struct {
	ID                   StationID `json:"id"`
	Name                 string    `json:"name"`
	Role                 string    `json:"role"`
	Ready                bool      `json:"ready"`
	Version              string    `json:"ver"`
	DetectedPath         string    `json:"detectedPath,omitempty"`
	EffectivePath        string    `json:"effectivePath,omitempty"`
	Overridden           bool      `json:"overridden"`
	AvailableModels      []string  `json:"availableModels,omitempty"`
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
	Name    string `json:"name"`
	Path    string `json:"path"`
	IsGit   bool   `json:"isGit"`
	Default bool   `json:"default,omitempty"`
}

// AppSettings persists all appearance, desktop, sync, concurrency, DND & isolation preferences (§5).
type AppSettings struct {
	// Appearance (§5.2–§5.4)
	ThemeID       string `json:"themeId"`
	ColorMode     string `json:"colorMode"` // dark | light | system
	CustomAccent  string `json:"customAccent,omitempty"`
	FontPreset    string `json:"fontPreset,omitempty"` // modern | yahei | serif | mono
	FontScale     int    `json:"fontScale,omitempty"`  // 92 | 100 | 108 | 116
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
	MaxConcurrency     int             `json:"maxConcurrency"`
	SyncIntervalMin    int             `json:"syncIntervalMin"`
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
	YunxiaoSyncIntervalSec int      `json:"yunxiaoSyncIntervalSec"` // 15=real-time, 30, 60, 300, 900, 0=manual
	YunxiaoTwoWaySync      bool     `json:"yunxiaoTwoWaySync"`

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
	DingTalkStartTime      string                        `json:"dingTalkStartTime,omitempty"`      // "09:00"
	DingTalkEndTime        string                        `json:"dingTalkEndTime,omitempty"`        // "22:00"
	DingTalkAtMeAlways     bool                          `json:"dingTalkAtMeAlways"`               // allow @me 24/7 outside active schedule
	DingTalkAgentStation   string                        `json:"dingTalkAgentStation,omitempty"`   // "" (auto) | claude | codex | agy | api
	DingTalkWatchDirect      bool                          `json:"dingTalkWatchDirect"`              // monitor direct messages
	DingTalkWatchGroup       bool                          `json:"dingTalkWatchGroup"`               // monitor active/watch groups
	DingTalkWatchSelfReply   bool                          `json:"dingTalkWatchSelfReply"`           // monitor own replies 24/7 for progress/closure
	DingTalkBlockAtMeIgnored bool                          `json:"dingTalkBlockAtMeIgnored"`         // block @me inside ignored groups/senders
	DingTalkAtMeDebounceSec  int                           `json:"dingTalkAtMeDebounceSec"`          // burst debounce for @me & self-reply (default 10s)
	DingTalkMsgDebounceSec   int                           `json:"dingTalkMsgDebounceSec"`           // burst debounce for direct & group msgs (default 30s)
	DingTalkFallbackMin      int                           `json:"dingTalkFallbackMin"`              // fallback poll interval in minutes (0=off)
	DingTalkSyncToDida       bool                          `json:"dingTalkSyncToDida"`               // optionally mirror new DingTalk todos to Dida365
	DingTalkWatchGroups      []string                      `json:"dingTalkWatchGroups,omitempty"`    // focus groups watched even without @me
	DingTalkIgnoreGroups     []string                      `json:"dingTalkIgnoreGroups,omitempty"`   // ignored group names
	DingTalkIgnoreUsers      []string                      `json:"dingTalkIgnoreUsers,omitempty"`    // ignored sender names
	DingTalkIgnoreKeywords   []string                      `json:"dingTalkIgnoreKeywords,omitempty"` // ignored sender/group keywords
	DingTalkSelfAliases      []string                      `json:"dingTalkSelfAliases,omitempty"`    // user names/aliases for self-reply & triage
	DingTalkSelfOpenID       string                        `json:"dingTalkSelfOpenId,omitempty"`     // optional openDingTalkId for exact self detection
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
	CustomAgents         []CustomAgentConfig           `json:"customAgents,omitempty"`
	MCPServers           []MCPServerConfig             `json:"mcpServers,omitempty"`
}

// PromptTemplate is a reusable user-defined dispatch note snippet.
type PromptTemplate struct {
	Label string `json:"label"`
	Text  string `json:"text"`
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
		AutostartEnabled:       true,
		AutostartSilent:        true,
		CloseToTray:            true,
		MinimizeToTray:         false,
		MaxConcurrency:         4,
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
		YunxiaoEndpoint:        "http://127.0.0.1:3425/mcp/magpie/hub/claude",
		DingTalkMode:           "native_dws",
		DingTalkActiveDays:     []int{1, 2, 3, 4, 5},
		DingTalkStartTime:      "09:00",
		DingTalkEndTime:        "22:00",
		DingTalkAtMeAlways:     true,
		DingTalkAgentStation:   "",
		DingTalkWatchDirect:      true,
		DingTalkWatchGroup:       true,
		DingTalkWatchSelfReply:   true,
		DingTalkBlockAtMeIgnored: false,
		DingTalkAtMeDebounceSec:  10,
		DingTalkMsgDebounceSec:   30,
		DingTalkFallbackMin:      15,
		DingTalkSyncToDida:       false,
		DingTalkWatchGroups:      []string{},
		DingTalkIgnoreGroups:     []string{},
		DingTalkIgnoreUsers:      []string{},
		DingTalkIgnoreKeywords:   []string{"告警", "监控", "通知", "机器人", "助手", "审批", "应用中心", "播报", "推送"},
		DingTalkSelfAliases:      []string{},
		DingTalkSelfOpenID:       "",
		StationOverrides:       map[StationID]StationOverride{},
		CustomAgents:           []CustomAgentConfig{},
		MCPServers:             []MCPServerConfig{},
		Repos:                  []RepoEntry{},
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

// DingTalkRuntimeStatus reports live state of StarHelm's built-in DingTalk listener & agent triage worker.
type DingTalkRuntimeStatus struct {
	Mode         string              `json:"mode"`
	Running      bool                `json:"running"`
	InActiveTime bool                `json:"inActiveTime"`
	ScheduleText string              `json:"scheduleText"`
	AgentEngine  string              `json:"agentEngine,omitempty"`
	LastSyncAt   string              `json:"lastSyncAt,omitempty"`
	LastError    string              `json:"lastError,omitempty"`
	HandledCount int                 `json:"handledCount"`
	CreatedCount int                 `json:"createdCount"`
	Logs         []DingTalkIntakeLog `json:"logs,omitempty"`
}

// Snapshot is the complete state pushed to the UI on boot or refresh.
type Snapshot struct {
	Tasks           []Task                 `json:"tasks"`
	Stations        []StationProbe         `json:"stations"`
	Sources         []SourceStatus         `json:"sources"`
	DingTalkJobs    []DingTalkJobHealth    `json:"dingTalkJobs"`
	DingTalkRuntime *DingTalkRuntimeStatus `json:"dingTalkRuntime,omitempty"`
	DWSStatus       *DWSStatus             `json:"dwsStatus,omitempty"`
	Settings        AppSettings            `json:"settings"`
	UsedSlots       int                    `json:"usedSlots"`
	MaxSlots        int                    `json:"maxSlots"`
	AttentionCnt    int                    `json:"attentionCount"`
	InDND             bool                   `json:"inDnd"`
	RetentionDue      int                    `json:"retentionDue"`
	StartupRecovering bool                   `json:"startupRecovering,omitempty"`
	StateVersion      uint64                 `json:"stateVersion"`
}

// DispatchRequest carries the preflight form data for single or multi-task dispatch.
type DispatchRequest struct {
	TaskIDs        []string       `json:"taskIds"`
	StationID      StationID      `json:"stationId"`
	Strategy       string         `json:"strategy"` // single | merge | split
	RepoPath       string         `json:"repoPath"`
	IsCodeTask     bool           `json:"isCodeTask"`
	PermissionMode PermissionMode `json:"mode"`
	Model          string         `json:"model,omitempty"`
	Effort         string         `json:"effort,omitempty"`
	Sandbox        string         `json:"sandbox,omitempty"`
	ExtraNotes     string         `json:"extraNotes"`
	AttachmentIDs  []string       `json:"attachmentIds,omitempty"`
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
	Path           string `json:"path,omitempty"`
	Version        string `json:"version,omitempty"`
	Authenticated  bool   `json:"authenticated"`
	CorpName       string `json:"corpName,omitempty"`
	Reason         string `json:"reason,omitempty"`
}

// DingTalkMention represents a DingTalk user to @mention in a group message.
type DingTalkMention struct {
	OpenDingTalkID string `json:"openDingTalkId"`
	Name           string `json:"name,omitempty"`
}

// DingTalkReplyRequest sends a confirmed reply via dws or falls back to clipboard + DingTalk launch.
type DingTalkReplyRequest struct {
	TaskID      string            `json:"taskId"`
	TargetMode  string            `json:"targetMode"`            // group | dm
	Target      string            `json:"target"`                // display name (group name or person name)
	TargetID    string            `json:"targetId,omitempty"`    // openConversationId (group) or openDingTalkId (dm)
	Content     string            `json:"content"`
	AITag       bool              `json:"aiTag"`
	Quote       bool              `json:"quote,omitempty"`       // send native DingTalk quote reply when RefMsgID is set
	RefMsgID    string            `json:"refMsgId,omitempty"`    // original openMessageId to quote
	RefConvID   string            `json:"refConvId,omitempty"`   // original openConversationId (for same-chat verification)
	RefSenderID string            `json:"refSenderId,omitempty"` // original sender openDingTalkId
	Mentions    []DingTalkMention `json:"mentions,omitempty"`    // group @mentions
	AtAll       bool              `json:"atAll,omitempty"`       // @所有人 (group only)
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

// DingTalkReplyContext provides auto-resolved defaults (group/dm, quote message, default @requester) for a task.
type DingTalkReplyContext struct {
	TaskID         string                 `json:"taskId"`
	SourceMode     string                 `json:"sourceMode"` // group | dm | none
	TargetMode     string                 `json:"targetMode"` // group | dm
	TargetName     string                 `json:"targetName,omitempty"`
	TargetID       string                 `json:"targetId,omitempty"`
	CanQuote       bool                   `json:"canQuote"`
	RefConvID      string                 `json:"refConvId,omitempty"`
	RefMsgID       string                 `json:"refMsgId,omitempty"`
	RefSenderID    string                 `json:"refSenderId,omitempty"`
	RefSenderName  string                 `json:"refSenderName,omitempty"`
	RefText        string                 `json:"refText,omitempty"`
	DefaultMention *DingTalkMention       `json:"defaultMention,omitempty"`
	GroupMembers   []DingTalkPersonOption `json:"groupMembers,omitempty"`
}

// DingTalkDirectory caches selectable DingTalk groups and colleagues for the reply modal.
type DingTalkDirectory struct {
	Groups []DingTalkGroupOption  `json:"groups"`
	People []DingTalkPersonOption `json:"people"`
}

// DingTalkReplyResult reports how the DingTalk reply was delivered.
type DingTalkReplyResult struct {
	Sent    bool   `json:"sent"`
	Method  string `json:"method"` // dws_group_reply | dws_dm_reply | dws_group | dws_dm | fallback_clipboard
	Target  string `json:"target"`
	Message string `json:"message"`
	Raw     string `json:"raw,omitempty"`
}

// PolishReplyRequest requests AI-styled drafting/polishing for a DingTalk reply.
type PolishReplyRequest struct {
	TaskID       string `json:"taskId"`
	Draft        string `json:"draft"`
	Style        string `json:"style"` // professional | tech_report | sync_progress | schedule | one_liner | custom
	CustomPrompt string `json:"customPrompt,omitempty"`
	Target       string `json:"target,omitempty"`
	Engine       string `json:"engine,omitempty"` // optional per-request AI station/engine override
}

// PolishReplyResult holds the polished DingTalk reply text and engine attribution.
type PolishReplyResult struct {
	Reply       string `json:"reply"`
	Engine      string `json:"engine"`
	StyleLabel  string `json:"styleLabel"`
	Fallback    bool   `json:"fallback,omitempty"`
	ErrorDetail string `json:"errorDetail,omitempty"`
}

// AttachmentInput carries a clipboard screenshot or dragged file uploaded from the UI.
type AttachmentInput struct {
	Name       string `json:"name"`
	MimeType   string `json:"mimeType"`
	DataBase64 string `json:"dataBase64"`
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
