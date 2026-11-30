package agents

import (
	"context"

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
	OrcaPaneKey       string // durable Orca tabId:leafId surviving Orca restart & PC reboot
	OrcaSessionID     string // durable Orca session UUID
	OrcaWorktreeID    string // durable Orca worktree/folder selector
	OrcaResumeCmd     string // underlying agent CLI resume command (e.g. agy --conversation "...")
	PermissionMode    domain.PermissionMode
	Model             string // optional CLI --model slug/alias
	Effort            string // optional CLI --effort (low|medium|high|xhigh|max)
	Sandbox           string // "" (follow mode) | on | off
	IsolationPolicy   domain.IsolationPolicy
	EmptyMCPConfig    string // path to {"mcpServers":{}} for Claude Code full_isolation mode
	AgySettingsConfig string // path to official Antigravity CLI settings.json (permissions.deny)
}

// EventKind categorizes live events emitted by a running agent session.
type EventKind string

const (
	EventStep              EventKind = "step"
	EventTermScreen        EventKind = "term_screen"
	EventSessionID         EventKind = "session"
	EventCheckpoint        EventKind = "checkpoint"
	EventCheckpointCleared EventKind = "checkpoint_cleared"
	EventHeartbeat         EventKind = "heartbeat"
	EventCompleted         EventKind = "completed"
	EventFailed            EventKind = "failed"
)

// AgentEvent is emitted asynchronously from an agent runner to the scheduler.
type AgentEvent struct {
	Kind           EventKind
	Step           *domain.StepEvent
	Screen         string // full rendered native terminal screen snapshot (for Orca / TUI agents)
	ReplaceScreen  bool   // true when Screen is an authoritative full-history backfill rather than a viewport delta
	SessionID      string
	OrcaPaneKey    string
	OrcaSessionID  string
	OrcaWorktreeID string
	OrcaResumeCmd  string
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
	SessionID      string
	TaskTitle      string
	RepoPath       string
	WorkspacePath  string
	OrcaPaneKey    string
	OrcaSessionID  string
	OrcaWorktreeID string
	OrcaResumeCmd          string
	AllowReopen            bool
	SkipFullScreenIfActive bool // fast startup path: reuse agent-list cache and avoid slow 4-page full-screen scrollback reads
	SkipScreenIfIdle       bool // fast startup path for already-StatusReview tasks: skip screen read when agent is still idle/done
	UsedHandles            map[string]bool
}

// DesktopSessionInfo summarizes the live state of an Orca or T3 Code desktop session for bidirectional sync.
type DesktopSessionInfo struct {
	Found          bool
	State          string // working | waiting | done | failed | unknown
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

// TerminalInteractiveHandle is optionally implemented by PTY/terminal-backed sessions
// (such as Orca Desktop managed terminals) to support real-time raw keystrokes, control
// sequences (Esc/Ctrl+C/Ctrl+O/Tab/Arrows), and interactive line submission.
type TerminalInteractiveHandle interface {
	SendTerminalInput(ctx context.Context, text string, enter, interrupt, raw bool) error
}

// StructuredCheckpointHandle is optionally implemented by interactive TUI sessions (such as Orca Desktop
// managed terminals) so structured checkpoint option selections can drive native TUI checkboxes/menus or Write-in cleanly.
type StructuredCheckpointHandle interface {
	ReplyCheckpointOptions(ctx context.Context, selectedOptions []string, extraText string, fallbackCombined string) error
}

// Runner launches or resumes a session on a specific agent engine.
type Runner interface {
	StationID() domain.StationID
	Start(ctx context.Context, spec RunSpec, emit func(AgentEvent)) (SessionHandle, error)
}
