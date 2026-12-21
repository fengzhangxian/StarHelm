package agents

import (
	"context"
	"time"

	"starhelm/internal/domain"
)

// RunSpec contains all parameters needed to start or resume one agent execution instance.
type RunSpec struct {
	TaskID            string
	TaskTitle         string
	RunID             string
	StationID         domain.StationID
	ExecutablePath    string
	CustomArgs        string
	RepoPath          string
	WorkDir           string
	AttachDir         string
	Prompt            string
	ResumePrompt      string // delta-only message sent when resuming an existing session (rework/steer/checkpoint reply)
	ResumeSessionID   string
	OrcaPaneKey          string // durable Orca tabId:leafId surviving Orca restart & PC reboot
	OrcaSessionID        string // durable Orca session UUID
	OrcaWorktreeID         string // durable Orca worktree/folder selector
	OrcaResumeCmd          string // underlying agent CLI resume command (e.g. agy --conversation "...")
	ExternalTranscriptPath string // optional known local JSONL transcript path for SSOT rendering
	SubAgent               string // explicit internal agent/provider id (Orca --agent or T3 Code --provider)
	SubAgentDefaultModel string // fallback model slug when T3 Code --provider requires an explicit --model
	PermissionMode       domain.PermissionMode
	Model             string // optional CLI --model slug/alias
	Effort            string // optional CLI --effort (low|medium|high|xhigh|max)
	Sandbox           string // "" (follow mode) | on | off
	IsolationPolicy   domain.IsolationPolicy
	EmptyMCPConfig    string                   // path to {"mcpServers":{}} for Claude Code full_isolation mode
	AgySettingsConfig string                   // path to official Antigravity CLI settings.json (permissions.deny)
	StationOverride   domain.StationOverride   // full station override (launchMode, profile, baseUrl, apiKey, etc.)
	CustomAgent       *domain.CustomAgentConfig // populated for custom:* agent stations
	MCPServers        []domain.MCPServerConfig // resolved enabled MCP servers mounted on a custom agent
	UsedHandles       map[string]bool          // Orca handles already owned by other active tasks
	IsFocused         func() bool              // optional live focus/visibility probe so background pollers yield CPU to focused terminals
	RecentInputAt     time.Time                // non-zero when reattaching immediately after SendTerminalInput on a review/paused terminal
}

// EventKind categorizes live events emitted by a running agent session.
type EventKind string

const (
	EventStep              EventKind = "step"
	EventTermScreen        EventKind = "term_screen"
	EventPtyChunk          EventKind = "pty_chunk"
	EventTurnActive        EventKind = "turn_active" // interactive live PTY started a new user-initiated turn while parked in StatusReview/Paused
	EventSessionID         EventKind = "session"
	EventCheckpoint        EventKind = "checkpoint"
	EventCheckpointCleared EventKind = "checkpoint_cleared"
	EventHeartbeat         EventKind = "heartbeat"
	EventPaused            EventKind = "paused"
	EventCompleted         EventKind = "completed"
	EventFailed            EventKind = "failed"
)

// AgentEvent is emitted asynchronously from an agent runner to the scheduler.
type AgentEvent struct {
	Kind           EventKind
	RunID          string // optional stamped runID from warm-reusable sessions (e.g. NativePTYHandle)
	Step           *domain.StepEvent
	Screen         string // full rendered native terminal screen snapshot (for Orca / TUI agents)
	MainHash       string // optional content hash of immutable SSOT main body (enables ultra-light dockOnly IPC when unchanged)
	DockScreen     string // optional live-only footer/spinner/pills dock fragment (<500B) paired with MainHash
	DockOnlySafe   bool   // true when DockScreen contains ONLY dock chrome (no Question TUI / checklist that renders inside termBody)
	ReplaceScreen  bool   // true when Screen is an authoritative SSOT snapshot (skip MergeOrcaScreenHistory stitching)
	PrependScroll  bool   // true ONLY when older history was prepended at the top (anchors viewport scrollTop)
	PtyData        []byte // raw ANSI/UTF-8 bytes from a StarHelm-managed native PTY
	PtySeq         uint64 // monotonic byte sequence end for RingBuffer synchronization
	PtyReset       bool   // true when frontend xterm should clear before writing PtyData
	SessionID      string
	OrcaPaneKey    string
	OrcaSessionID  string
	OrcaWorktreeID string
	OrcaResumeCmd  string
	Reopened       bool   // true when Orca Stage-2 opened a brand-new terminal tab (stale OrcaSessionID must be cleared)
	Phase          string // optional task phase hint (e.g. for EventPaused)
	WorkspacePath  string // optional updated workspace path (e.g., Orca-created worktree or resolved T3 project dir)
	BranchName     string // optional updated git branch (e.g., Orca-created worktree branch)
	Checkpoint     *domain.Checkpoint
	Summary        string
	VerifyResult   string
	Caveats        string
	Files          []domain.FileChange
	Error          string
}

// OrcaRecoveryRequest carries durable metadata used to rebind rotated Orca handles or reopen closed sessions after reboot.
type OrcaRecoveryRequest struct {
	TaskID                 string
	SessionID              string
	TaskTitle              string
	RepoPath               string
	WorkspacePath          string
	OrcaPaneKey            string
	OrcaSessionID          string
	OrcaWorktreeID           string
	OrcaResumeCmd            string
	ExternalTranscriptPath   string
	PermissionMode           domain.PermissionMode
	Sandbox                  string
	AllowReopen              bool
	BypassCache              bool
	ExactOnly                bool            // true for CloseDesktopSession: never fuzzy-match Stage 1c (prevents closing unrelated tabs!)
	TryAcquireReopen         func() bool     // optional gate called ONLY right before Stage-2 reopen (never burns cooldown for live sessions)
	SkipFullScreenIfActive   bool            // fast startup path: reuse agent-list cache and avoid slow 4-page full-screen scrollback reads
	SkipScreenIfIdle         bool            // fast startup path for already-StatusReview tasks: skip screen read when agent is still idle/done
	CheckInterruptedOnActive bool            // verify paused tasks against live viewport before trusting stale cached "working"/"waiting"
	UsedHandles              map[string]bool // handles owned by other active tasks
	ExcludeHandles         map[string]bool // exited/broken handles that must NOT be re-matched by Stage 0/1/recent-reopen
}

// DesktopSessionInfo summarizes the live state of an Orca or T3 Code desktop session for bidirectional sync.
type DesktopSessionInfo struct {
	Found          bool
	State          string    // working | waiting | done | failed | interrupted | unknown
	UpdatedAt      time.Time // file mtime or remote session timestamp when available
	LatestMessage  string
	LiveScreen     string
	WorkspacePath  string
	SessionID      string // resolved live handle (may differ from stored handle after reboot rebind/reopen)
	OrcaPaneKey    string
	OrcaSessionID  string
	OrcaWorktreeID string
	OrcaResumeCmd  string
	Rebound        bool
	Reopened       bool
}

// SessionHandle controls one live agent execution instance.
type SessionHandle interface {
	SendInput(ctx context.Context, text string) error
	Abort() error
	Detach() error
	SessionID() string
	Detachable() bool
}

// RunConfigUpdater is optionally implemented by SessionHandles that support updating
// model, reasoning effort, approval mode, and sandbox flags live between turns.
type RunConfigUpdater interface {
	UpdateRunConfig(model, effort string, mode domain.PermissionMode, sandbox, agySettings string)
}

// PendingPromptDrainer is optionally implemented by SessionHandles that queue follow-up steer prompts
// so hot-restart can preserve queued prompts instead of dropping them on Abort().
type PendingPromptDrainer interface {
	DrainPendingPrompts() []string
}

// ImmediateInputHandle is optionally implemented by SessionHandles that support steering/preempting
// an active turn immediately rather than queuing behind the current turn.
type ImmediateInputHandle interface {
	SendInputImmediate(ctx context.Context, text string) error
}

// TerminalInteractiveHandle is optionally implemented by PTY/terminal-backed sessions
// (such as Orca Desktop managed terminals) to support real-time raw keystrokes, control
// sequences (Esc/Ctrl+C/Ctrl+O/Tab/Arrows), and interactive line submission.
type TerminalInteractiveHandle interface {
	SendTerminalInput(ctx context.Context, text string, enter, interrupt, raw bool) error
}

// ImmediateTerminalHandle is optionally implemented by PTY/terminal-backed sessions that support
// triggering CLI-specific mid-turn immediate delivery (such as Antigravity CLI Alt+M flush).
type ImmediateTerminalHandle interface {
	SendTerminalInputImmediate(ctx context.Context, text string, enter, interrupt, raw bool) error
}

// NativePTYHandle is implemented by StarHelm-managed ConPTY/PTY interactive CLI sessions.
// Unlike external desktop sessions (Orca/T3), StarHelm owns the PTY process tree and always
// stops it gracefully on app exit while preserving SessionID for --resume continuation.
type NativePTYHandle interface {
	TerminalInteractiveHandle
	WriteRaw(data []byte) error
	Resize(cols, rows int) error
	ReplaySnapshot() (data []byte, seq uint64, cols, rows int)
	PlainScreen() string
	IsAlive() bool
	GracefulQuit() error
	SetRunID(runID string)
}

// StructuredCheckpointHandle is optionally implemented by interactive TUI sessions (such as Orca Desktop
// managed terminals) so structured checkpoint option selections can drive native TUI checkboxes/menus or Write-in cleanly.
type StructuredCheckpointHandle interface {
	ReplyCheckpointOptions(ctx context.Context, selectedOptions []string, extraText string, fallbackCombined string) error
}

// FastRefreshHandle is optionally implemented by live polling sessions so UI focus changes
// or interactive user actions can immediately wake the watcher and async state reader.
type FastRefreshHandle interface {
	TriggerFastRefresh()
}

// TurnActiveChecker is optionally implemented by warm PTY sessions so the scheduler can
// synchronously observe whether a raw terminal input just armed a new active turn.
type TurnActiveChecker interface {
	IsTurnActive() bool
}

// Runner launches or resumes a session on a specific agent engine.
type Runner interface {
	StationID() domain.StationID
	Start(ctx context.Context, spec RunSpec, emit func(AgentEvent)) (SessionHandle, error)
}
