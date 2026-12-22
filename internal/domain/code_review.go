package domain

import (
	"strings"
	"time"
)

// CodeReviewStatus represents the lifecycle state of a single MR code review item.
type CodeReviewStatus string

const (
	CRStatusQueued          CodeReviewStatus = "queued"           // Waiting for an independent code-review concurrency slot
	CRStatusReviewing       CodeReviewStatus = "reviewing"        // Currently being analyzed by AI
	CRStatusAwaitingConfirm CodeReviewStatus = "awaiting_confirm" // Local review ready; awaiting user confirmation to submit to Yunxiao
	CRStatusDraftSaved      CodeReviewStatus = "draft_saved"      // Draft comments created in Yunxiao; awaiting publish
	CRStatusPassed          CodeReviewStatus = "passed"           // Approved (PASS) on Yunxiao
	CRStatusCommented       CodeReviewStatus = "commented"        // Review comments posted on Yunxiao (without blocking)
	CRStatusRejected        CodeReviewStatus = "rejected"         // Submitted as NOT_PASS on Yunxiao
	CRStatusManualTaken     CodeReviewStatus = "manual_taken"     // User already reviewed/approved manually on Yunxiao
	CRStatusSkipped         CodeReviewStatus = "skipped"          // Skipped (self-authored, WIP/Draft, excluded repo, dismissed)
	CRStatusClosed          CodeReviewStatus = "closed"           // MR merged or closed before review submission
	CRStatusFailed          CodeReviewStatus = "failed"           // Fetch or AI execution error (retryable)
)

// CodeReviewWritebackMode controls how aggressively StarHelm writes review results back to Yunxiao.
const (
	CRWritebackLocalOnly = "local_only" // Generate local report only; user clicks once to submit
	CRWritebackDraft     = "draft"      // Auto-create Yunxiao draft comments (draft=true); user confirms publish
	CRWritebackSemiAuto  = "semi_auto"  // Low-risk + zero issues => auto PASS; issues or high-risk => await confirmation
	CRWritebackFullAuto  = "full_auto"  // Zero issues => auto PASS; issues => auto publish comments / NOT_PASS
)

// CodeReviewIssueAction controls what opinion to send when blocking/suggestion issues are found.
const (
	CRIssueActionCommentOnly = "comment_only" // Post review comments without submitting NOT_PASS
	CRIssueActionNotPass     = "not_pass"     // Submit NOT_PASS alongside comments
)

// CodeReviewCommentFormat controls whether review feedback is posted as inline + summary or global only.
const (
	CRCommentFormatInlineAndSummary = "inline_and_summary"
	CRCommentFormatGlobalOnly       = "global_only"
)

// CodeReviewConfig holds all settings for the optional, plugin-ready Code Review module.
type CodeReviewConfig struct {
	AutoPollEnabled       bool              `json:"autoPollEnabled"`
	PollIntervalSec       int               `json:"pollIntervalSec"`       // 30 | 60 | 120 | 300 | 600 | 0 (manual)
	MaxConcurrency        int               `json:"maxConcurrency"`        // Independent worker slots (1..8, default 2)
	Station               string            `json:"station,omitempty"`     // "" (auto) | claude | codex | agy | cursor | orca | t3code | cloud_ai | custom:...
	SubAgent              string            `json:"subAgent,omitempty"`    // Host sub-agent override for orca/t3code
	Model                 string            `json:"model,omitempty"`       // Optional model override
	Effort                string            `json:"effort,omitempty"`      // "" | low | medium | high
	WritebackMode         string            `json:"writebackMode"`         // local_only | draft | semi_auto | full_auto
	IssueAction           string            `json:"issueAction"`           // comment_only | not_pass
	CommentFormat         string            `json:"commentFormat"`         // inline_and_summary | global_only
	PassCommentTemplate   string            `json:"passCommentTemplate,omitempty"`
	SkipSelfAuthored      bool              `json:"skipSelfAuthored"`
	SkipDraftOrWIP        bool              `json:"skipDraftOrWip"`
	OnlyAfterEnabled      bool              `json:"onlyAfterEnabled"`      // Skip ancient MRs updated before feature was enabled
	EnabledAt             string            `json:"enabledAt,omitempty"`   // RFC3339 timestamp recorded when CodeReview was enabled
	LookbackHours         int               `json:"lookbackHours"`         // Fallback lookback window (default 24h)
	ProtectedBranches     []string          `json:"protectedBranches"`     // High-risk target branches requiring confirmation in semi_auto
	MaxAutoPassLines      int               `json:"maxAutoPassLines"`      // Changed lines threshold above which semi_auto requires confirmation
	MaxAutoPassFiles      int               `json:"maxAutoPassFiles"`      // Changed files threshold above which semi_auto requires confirmation
	SensitivePathKeywords []string          `json:"sensitivePathKeywords"` // Path substrings triggering high-risk confirmation in semi_auto
	IncludeRepos          []string          `json:"includeRepos"`          // Empty = all repos
	ExcludeRepos          []string          `json:"excludeRepos"`          // Excluded repo names/IDs
	GlobalRules           string            `json:"globalRules,omitempty"` // Global review preferences / ignore rules
	RepoRules             map[string]string `json:"repoRules,omitempty"`   // repoKey -> per-repo review guidelines
	AlibabaP3CEnabled     *bool             `json:"alibabaP3cEnabled,omitempty"` // Built-in Alibaba Java Coding Guidelines (P3C) core rules (default true)
}

// IsAlibabaP3CEnabled returns whether built-in Alibaba Java P3C core rules are enabled (defaults to true).
func (c CodeReviewConfig) IsAlibabaP3CEnabled() bool {
	return c.AlibabaP3CEnabled == nil || *c.AlibabaP3CEnabled
}

func boolPtr(v bool) *bool { return &v }

// DefaultCodeReviewConfig returns safe, balanced initial defaults.
func DefaultCodeReviewConfig() CodeReviewConfig {
	return CodeReviewConfig{
		AutoPollEnabled:     true,
		PollIntervalSec:     60,
		MaxConcurrency:      2,
		WritebackMode:       CRWritebackLocalOnly,
		IssueAction:         CRIssueActionCommentOnly,
		CommentFormat:       CRCommentFormatInlineAndSummary,
		SkipSelfAuthored:    true,
		SkipDraftOrWIP:      false,
		OnlyAfterEnabled:    true,
		LookbackHours:       24,
		ProtectedBranches:   []string{"main", "master", "release/prod", "prod", "production"},
		MaxAutoPassLines:    400,
		MaxAutoPassFiles:    15,
		SensitivePathKeywords: []string{"migration", ".sql", "auth", "security", "payment", "billing", "apollo", "prod", "secret", "permission"},
		IncludeRepos:        []string{},
		ExcludeRepos:        []string{},
		RepoRules:           map[string]string{},
		AlibabaP3CEnabled:   boolPtr(true),
	}
}

// NormalizeCodeReviewConfig fills invalid or missing fields with sane defaults.
func NormalizeCodeReviewConfig(in *CodeReviewConfig) CodeReviewConfig {
	def := DefaultCodeReviewConfig()
	if in == nil {
		return def
	}
	out := *in
	if out.PollIntervalSec < 0 {
		out.PollIntervalSec = def.PollIntervalSec
	}
	if out.PollIntervalSec > 0 && out.PollIntervalSec < 30 {
		out.PollIntervalSec = 30
	}
	if out.MaxConcurrency < 1 {
		out.MaxConcurrency = def.MaxConcurrency
	}
	if out.MaxConcurrency > 8 {
		out.MaxConcurrency = 8
	}
	switch strings.ToLower(strings.TrimSpace(out.WritebackMode)) {
	case CRWritebackLocalOnly, CRWritebackDraft, CRWritebackSemiAuto, CRWritebackFullAuto:
		out.WritebackMode = strings.ToLower(strings.TrimSpace(out.WritebackMode))
	default:
		out.WritebackMode = def.WritebackMode
	}
	switch strings.ToLower(strings.TrimSpace(out.IssueAction)) {
	case CRIssueActionCommentOnly, CRIssueActionNotPass:
		out.IssueAction = strings.ToLower(strings.TrimSpace(out.IssueAction))
	default:
		out.IssueAction = def.IssueAction
	}
	switch strings.ToLower(strings.TrimSpace(out.CommentFormat)) {
	case CRCommentFormatInlineAndSummary, CRCommentFormatGlobalOnly:
		out.CommentFormat = strings.ToLower(strings.TrimSpace(out.CommentFormat))
	default:
		out.CommentFormat = def.CommentFormat
	}
	if out.LookbackHours <= 0 {
		out.LookbackHours = def.LookbackHours
	}
	if out.MaxAutoPassLines <= 0 {
		out.MaxAutoPassLines = def.MaxAutoPassLines
	}
	if out.MaxAutoPassFiles <= 0 {
		out.MaxAutoPassFiles = def.MaxAutoPassFiles
	}
	if out.ProtectedBranches == nil {
		out.ProtectedBranches = append([]string(nil), def.ProtectedBranches...)
	}
	if out.SensitivePathKeywords == nil {
		out.SensitivePathKeywords = append([]string(nil), def.SensitivePathKeywords...)
	}
	if out.IncludeRepos == nil {
		out.IncludeRepos = []string{}
	}
	if out.ExcludeRepos == nil {
		out.ExcludeRepos = []string{}
	}
	if out.RepoRules == nil {
		out.RepoRules = map[string]string{}
	}
	if out.AlibabaP3CEnabled == nil {
		out.AlibabaP3CEnabled = boolPtr(true)
	}
	return out
}

// EffectiveCodeReviewConfig returns normalized CodeReviewConfig for AppSettings.
func (cfg AppSettings) EffectiveCodeReviewConfig() CodeReviewConfig {
	return NormalizeCodeReviewConfig(cfg.CodeReview)
}

// CodeReviewFinding describes a single issue discovered during code review.
type CodeReviewFinding struct {
	ID               string `json:"id"`
	Severity         string `json:"severity"` // blocker | suggestion
	FilePath         string `json:"filePath"`
	Line             int    `json:"line,omitempty"`
	LineEnd          int    `json:"lineEnd,omitempty"`
	Title            string `json:"title"`
	Detail           string `json:"detail"`
	Suggestion       string `json:"suggestion,omitempty"`
	Included         bool   `json:"included"`                   // User toggle: include when submitting to Yunxiao
	InlineValid      bool   `json:"inlineValid,omitempty"`      // True when FilePath+Line matches an exact changed hunk line
	FallbackToGlobal bool   `json:"fallbackToGlobal,omitempty"` // True if inline comment fell back to global summary
	YunxiaoCommentID string `json:"yunxiaoCommentId,omitempty"`
	Published        bool   `json:"published,omitempty"`
	IsDraft          bool   `json:"isDraft,omitempty"`
}

// CodeReviewDiffFileStat summarizes one changed file in the MR.
type CodeReviewDiffFileStat struct {
	Path      string `json:"path"`
	OldPath   string `json:"oldPath,omitempty"`
	NewFile   bool   `json:"newFile,omitempty"`
	Deleted   bool   `json:"deleted,omitempty"`
	Renamed   bool   `json:"renamed,omitempty"`
	Added     int    `json:"added"`
	DeletedLn int    `json:"deletedLines"`
}

// CodeReviewRoundRecord records one historical review round for incremental re-review context.
type CodeReviewRoundRecord struct {
	Round       int                 `json:"round"`
	PatchSetID  string              `json:"patchSetId,omitempty"`
	CommitSHA   string              `json:"commitSha,omitempty"`
	Verdict     string              `json:"verdict"`
	Summary     string              `json:"summary"`
	ChangeBrief string              `json:"changeBrief,omitempty"`
	Findings    []CodeReviewFinding `json:"findings,omitempty"`
	Engine      string              `json:"engine,omitempty"`
	SubmittedAs string              `json:"submittedAs,omitempty"` // "" | PASS | NOT_PASS | COMMENT_ONLY | DRAFT
	ReviewedAt  time.Time           `json:"reviewedAt"`
}

// CodeReviewItem is the self-contained persisted entity for one Yunxiao MR review.
type CodeReviewItem struct {
	ID                   string                   `json:"id"`
	SyncKey              string                   `json:"syncKey,omitempty"`
	OrgID                string                   `json:"orgId,omitempty"`
	RepoID               string                   `json:"repoId"`
	RepoName             string                   `json:"repoName"`
	RepoPath             string                   `json:"repoPath,omitempty"`
	LocalID              string                   `json:"localId"`
	Title                string                   `json:"title"`
	DisplayTitle         string                   `json:"displayTitle"` // e.g. 评审 bffoona #245 的 title 字段改动
	Description          string                   `json:"description,omitempty"`
	URL                  string                   `json:"url,omitempty"`
	AuthorID             string                   `json:"authorId,omitempty"`
	AuthorName           string                   `json:"authorName,omitempty"`
	SourceBranch         string                   `json:"sourceBranch,omitempty"`
	TargetBranch         string                   `json:"targetBranch,omitempty"`
	MRState              string                   `json:"mrState,omitempty"` // opened | merged | closed
	PatchSetBizID        string                   `json:"patchSetBizId,omitempty"`
	FromPatchSetBizID    string                   `json:"fromPatchSetBizId,omitempty"`
	ToPatchSetBizID      string                   `json:"toPatchSetBizId,omitempty"`
	HeadCommitSHA        string                   `json:"headCommitSha,omitempty"`
	BaseCommitSHA        string                   `json:"baseCommitSha,omitempty"`
	PatchSetCount        int                      `json:"patchSetCount,omitempty"`
	ChangedFiles         int                      `json:"changedFiles"`
	AddedLines           int                      `json:"addedLines"`
	DeletedLines         int                      `json:"deletedLines"`
	Files                []CodeReviewDiffFileStat `json:"files,omitempty"`
	DiffPreview           string                   `json:"diffPreview,omitempty"`
	LinkedTaskID          string                   `json:"linkedTaskId,omitempty"`
	LinkedWorkitemSerial  string                   `json:"linkedWorkitemSerial,omitempty"`
	LinkedWorkitemTitle   string                   `json:"linkedWorkitemTitle,omitempty"`
	LinkedWorkitemURL     string                   `json:"linkedWorkitemUrl,omitempty"`
	LinkedWorkitemSummary string                   `json:"linkedWorkitemSummary,omitempty"`
	ChangeBrief           string                   `json:"changeBrief,omitempty"`

	Status             CodeReviewStatus        `json:"status"`
	Verdict            string                  `json:"verdict,omitempty"` // "" | pass | issues | error
	RiskFlags          []string                `json:"riskFlags,omitempty"`
	HighRisk           bool                    `json:"highRisk,omitempty"`
	TriggerSource      string                  `json:"triggerSource,omitempty"` // auto | manual | incremental
	Engine             string                  `json:"engine,omitempty"`
	ReviewerHostID     string                  `json:"reviewerHostId,omitempty"`
	InspectedLocalRepo string                  `json:"inspectedLocalRepo,omitempty"`
	DurationMs         int64                   `json:"durationMs,omitempty"`
	Stage              string                  `json:"stage,omitempty"`
	ProgressText       string                  `json:"progressText,omitempty"`
	CompletedBatches   int                     `json:"completedBatches,omitempty"`
	TotalBatches       int                     `json:"totalBatches,omitempty"`
	StartedAt          *time.Time              `json:"startedAt,omitempty"`
	ErrorMsg           string                  `json:"errorMsg,omitempty"`
	Summary            string                  `json:"summary,omitempty"`
	Findings           []CodeReviewFinding     `json:"findings,omitempty"`
	DraftCommentIDs    []string                `json:"draftCommentIds,omitempty"`
	SubmittedOpinion   string                  `json:"submittedOpinion,omitempty"` // PASS | NOT_PASS | COMMENT_ONLY | DRAFT
	WritebackNote      string                  `json:"writebackNote,omitempty"`
	ReviewedPatchSetID string                  `json:"reviewedPatchSetId,omitempty"`
	ReviewedCommitSHA  string                  `json:"reviewedCommitSha,omitempty"`
	ReviewRound        int                     `json:"reviewRound"`
	History            []CodeReviewRoundRecord `json:"history,omitempty"`

	MRUpdatedAt    *time.Time `json:"mrUpdatedAt,omitempty"`
	LastSyncedAt   *time.Time `json:"lastSyncedAt,omitempty"`
	LastReviewedAt *time.Time `json:"lastReviewedAt,omitempty"`
	SubmittedAt    *time.Time `json:"submittedAt,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
}

// CodeReviewSummaryStats provides lightweight live counts for the nav rail badge and panel header.
type CodeReviewSummaryStats struct {
	Enabled         bool       `json:"enabled"`
	AutoPollEnabled bool       `json:"autoPollEnabled"`
	RunningCount    int        `json:"runningCount"`
	QueuedCount     int        `json:"queuedCount"`
	MaxConcurrency  int        `json:"maxConcurrency"`
	PendingCount    int        `json:"pendingCount"` // awaiting_confirm + draft_saved + failed
	PassedCount     int        `json:"passedCount"`
	IssuesCount     int        `json:"issuesCount"`
	TotalCount      int        `json:"totalCount"`
	LastPollAt      *time.Time `json:"lastPollAt,omitempty"`
	LastPollError   string     `json:"lastPollError,omitempty"`
	RateLimited     bool       `json:"rateLimited,omitempty"`
	RetryAfterAt    *time.Time `json:"retryAfterAt,omitempty"`
}

// SubmitCodeReviewRequest carries user-confirmed edits to publish to Yunxiao Codeup.
type SubmitCodeReviewRequest struct {
	ID            string              `json:"id"`
	Opinion       string              `json:"opinion"`                 // PASS | NOT_PASS | COMMENT_ONLY
	Summary       string              `json:"summary"`
	Findings      []CodeReviewFinding `json:"findings,omitempty"`
	CommentFormat string              `json:"commentFormat,omitempty"` // inline_and_summary | global_only
	AsDraft       bool                `json:"asDraft,omitempty"`
	Force         bool                `json:"force,omitempty"`
}
