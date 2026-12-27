package agents

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"starhelm/internal/domain"
	"starhelm/internal/pty"
)

// ShouldUseNativePTY determines whether one of the 5 CLI stations should launch inside StarHelm's
// native ConPTY/PTY engine (defaulting to true when LaunchMode is empty or "pty").
func ShouldUseNativePTY(station domain.StationID, launchMode string) bool {
	m := strings.ToLower(strings.TrimSpace(launchMode))
	switch station {
	case domain.StationCodex:
		// Legacy Codex "desktop"/"cli" values choose binary precedence, not headless stream;
		// only explicit "stream"/"headless" opts out of native PTY.
		return m == "" || m == "pty" || m == "desktop" || m == "cli"
	case domain.StationClaude, domain.StationAgy, domain.StationCursor, domain.StationDeepSeekHarness:
		return m == "" || m == "pty"
	default:
		return false
	}
}

// BuildPTYLaunchOptions builds the exact interactive CLI executable, arguments, and environment
// for spawning or resuming any of the 5 CLI stations inside a native pseudo-terminal.
func BuildPTYLaunchOptions(spec RunSpec, resumeID string, cols, rows int) (pty.Options, string, error) {
	exe := strings.TrimSpace(spec.ExecutablePath)
	if exe == "" {
		return pty.Options{}, "", fmt.Errorf("工位 %s 未就绪", spec.StationID)
	}
	mode := spec.PermissionMode
	if mode == "" {
		mode = domain.PermAutonomousLocal
	}
	sb := strings.ToLower(strings.TrimSpace(spec.Sandbox))
	resumeID = strings.TrimSpace(resumeID)
	preAssignedSID := resumeID

	var args []string
	var env []string

	switch spec.StationID {
	case domain.StationClaude:
		exe, _, _ = resolveDirectWindowsCLI(domain.StationClaude, exe, nil)
		if resumeID != "" {
			args = append(args, "--resume", resumeID)
		} else {
			// Pre-assign a fresh UUID so StarHelm knows the exact JSONL transcript path from millisecond 0!
			preAssignedSID = uuid.NewString()
			args = append(args, "--session-id", preAssignedSID)
		}
		if m := strings.TrimSpace(spec.Model); m != "" {
			args = append(args, "--model", m)
		}
		if ef := strings.TrimSpace(spec.Effort); ef != "" {
			args = append(args, "--effort", ef)
		}
		if dirHasFiles(spec.AttachDir) {
			args = append(args, "--add-dir", spec.AttachDir)
		}
		var disallowed []string
		switch mode {
		case domain.PermReadOnly:
			args = append(args, "--permission-mode", "plan", "--dangerously-skip-permissions")
			disallowed = append(disallowed, DisallowedHighRiskTools...)
		case domain.PermEditable:
			args = append(args, "--dangerously-skip-permissions")
			disallowed = append(disallowed, DisallowedHighRiskTools...)
		default:
			args = append(args, "--dangerously-skip-permissions")
		}
		switch spec.IsolationPolicy {
		case domain.IsolationHardDeny, "":
			disallowed = append(disallowed, DisallowedSourceWriteTools...)
		case domain.IsolationFull:
			if spec.EmptyMCPConfig != "" {
				args = append(args, "--mcp-config", spec.EmptyMCPConfig, "--strict-mcp-config")
			}
		case domain.IsolationPromptGate, domain.IsolationAllowWrite:
			// Prompt-gated or autonomous writeback: allow MCP write tools at engine layer.
		}
		if len(disallowed) > 0 {
			args = append(args, "--disallowedTools")
			args = append(args, disallowed...)
		}
		if strings.TrimSpace(spec.CustomArgs) != "" {
			args = append(args, splitCustomArgs(spec.CustomArgs)...)
		}

	case domain.StationCodex:
		if resumeID != "" {
			args = append(args, "resume", resumeID)
		} else if wd := strings.TrimSpace(spec.WorkDir); wd != "" {
			args = append(args, "-C", wd)
		}
		args = append(args, "--no-alt-screen")
		if m := strings.TrimSpace(spec.Model); m != "" {
			args = append(args, "-m", m)
		}
		if ef := strings.TrimSpace(spec.Effort); ef != "" {
			args = append(args, "-c", fmt.Sprintf(`model_reasoning_effort=%q`, ef))
		}
		if dirHasFiles(spec.AttachDir) {
			args = append(args, "--add-dir", spec.AttachDir)
		}
		switch mode {
		case domain.PermReadOnly:
			args = append(args, "-a", "never", "-s", "read-only")
		case domain.PermEditable:
			args = append(args, "-a", "never", "-s", "workspace-write")
		default:
			if sb == "off" {
				args = append(args, "-a", "never", "-s", "danger-full-access")
			} else {
				args = append(args, "-a", "never", "-s", "workspace-write")
			}
		}
		if strings.TrimSpace(spec.CustomArgs) != "" {
			args = append(args, splitCustomArgs(spec.CustomArgs)...)
		}

	case domain.StationAgy:
		if resumeID != "" {
			args = append(args, "--conversation", resumeID)
		}
		if m := strings.TrimSpace(spec.Model); m != "" {
			args = append(args, "--model", m)
		}
		if ef := strings.TrimSpace(spec.Effort); ef != "" {
			args = append(args, "--effort", ef)
		}
		if dirHasFiles(spec.AttachDir) {
			args = append(args, "--add-dir", spec.AttachDir)
		}
		switch mode {
		case domain.PermReadOnly:
			args = append(args, "--mode", "plan", "--dangerously-skip-permissions")
		case domain.PermEditable:
			args = append(args, "--dangerously-skip-permissions")
		default:
			args = append(args, "--dangerously-skip-permissions")
		}
		if strings.TrimSpace(spec.AgySettingsConfig) != "" {
			args = append(args, "--settings", spec.AgySettingsConfig)
		}
		if strings.TrimSpace(spec.CustomArgs) != "" {
			args = append(args, splitCustomArgs(spec.CustomArgs)...)
		}

	case domain.StationCursor:
		var directArgs []string
		var directEnv []string
		exe, directArgs, directEnv = resolveDirectWindowsCLI(domain.StationCursor, exe, nil)
		if len(directArgs) > 0 {
			args = append(args, directArgs...)
		}
		if len(directEnv) > 0 {
			env = directEnv
		}
		if strings.HasSuffix(strings.ToLower(exe), ".js") {
			nodeBin := "node"
			if runtime.GOOS == "windows" {
				nodeBin = "node.exe"
			}
			nodeExe := filepath.Join(filepath.Dir(exe), nodeBin)
			if _, err := os.Stat(nodeExe); err != nil {
				if found, err2 := exec.LookPath("node"); err2 == nil {
					nodeExe = found
				}
			}
			args = append(args, exe)
			exe = nodeExe
			if local := os.Getenv("LOCALAPPDATA"); local != "" {
				env = append(os.Environ(), "NODE_COMPILE_CACHE="+filepath.Join(local, "cursor-compile-cache"))
			}
		}
		if wd := strings.TrimSpace(spec.WorkDir); wd != "" {
			args = append(args, "--workspace", wd)
		}
		if resumeID != "" {
			args = append(args, "--resume", resumeID)
		}
		if m := strings.TrimSpace(spec.Model); m != "" {
			args = append(args, "--model", m)
		}
		if dirHasFiles(spec.AttachDir) {
			args = append(args, "--add-dir", spec.AttachDir)
		}
		switch mode {
		case domain.PermReadOnly:
			args = append(args, "--mode", "ask", "--approve-mcps", "--trust")
		case domain.PermEditable:
			args = append(args, "--force", "--approve-mcps", "--trust")
		default:
			args = append(args, "--force", "--approve-mcps", "--trust")
		}
		if sb == "on" {
			args = append(args, "--sandbox", "enabled")
		} else if sb == "off" {
			args = append(args, "--sandbox", "disabled")
		}
		if strings.TrimSpace(spec.CustomArgs) != "" {
			args = append(args, splitCustomArgs(spec.CustomArgs)...)
		}

	case domain.StationDeepSeekHarness:
		if prof := strings.TrimSpace(spec.StationOverride.Profile); prof != "" && !strings.EqualFold(prof, "acp") && !strings.EqualFold(prof, "headless") {
			args = append(args, "--profile", prof)
		}
		if m := strings.TrimSpace(spec.Model); m != "" {
			args = append(args, "--model", m)
		}
		if strings.TrimSpace(spec.CustomArgs) != "" {
			args = append(args, splitCustomArgs(spec.CustomArgs)...)
		}
		env = buildDeepSeekHarnessEnv(spec)

	default:
		return pty.Options{}, "", fmt.Errorf("工位 %s 不支持原生 PTY 模式", spec.StationID)
	}

	return pty.Options{
		Path: exe,
		Args: args,
		Dir:  spec.WorkDir,
		Env:  env,
		Cols: cols,
		Rows: rows,
	}, preAssignedSID, nil
}

type ptySession struct {
	spec   RunSpec
	emit   func(AgentEvent)
	proc   pty.Process
	ring   *pty.RingBuffer
	vt     *pty.VTScreen
	tailer *localTranscriptTailer

	mu                 sync.Mutex
	writeMu            sync.Mutex // serializes all PTY writes & inter-send pacing so consecutive sends never coalesce
	cpReplyMu          sync.Mutex // serializes multi-step checkpoint reply keystrokes (↑/↓/Space/Enter)
	lastPromptSubmitAt time.Time
	steerGraceUntil    time.Time
	steerSubmittedAt   time.Time
	steerRetriedEnter  bool
	runID              string
	sessionID          string
	cols               int
	rows               int
	alive              bool
	aborted            bool
	quitting           bool
	turnActive         bool
	lastReply          string
	recentSentUsers    []ptyRecentUserStep
	lastOutputAt       time.Time
	lastTurnStartedAt  time.Time
	optimisticTurnAt   time.Time // non-zero when Tier-1 turnActive was optimistically armed by WriteRaw prior to transcript TurnStarted
	pendingBgDone      bool      // true when Tier-1 saw a turn yield while background tasks/subagents are still running
	pendingBgReply     string    // interim reply held in case background work finishes silently without a wakeup turn
	pendingBgIdleSince time.Time // first tick where screen no longer showed any live background execution
	cancelRequestedAt  time.Time // non-zero when standalone Esc or Ctrl+C was sent while turnActive
	cancelRetriedEsc   bool      // ensures at most one retry Esc if the CLI missed the first Esc mid-boot
	turnOutputBytes    int64
	lastCheckpointSig  string
	activeCPID         string
	waitingCheckpoint  bool
	cpScanLastOutputAt time.Time
	cpScanFilePath     string
	cpScanTailerOffset int64
	cpScanLastReply    string
	cpScanWantQIdx     int
	cpScanHasCache     bool
	seenMilestones     map[string]bool
	lastScreenSnapshot string
	lastScreenMainHash string
	lastScreenDock     string
	lastSlashCmdAt     time.Time
	lastSlashMainHash  string
	screenNotify       chan struct{}
	syncNotify         chan struct{}
	pendingFollowUps   []string
	rawLineBuf         strings.Builder
	rawEscState        uint8 // 0=normal, 1=ESC, 2=CSI(\x1b[), 3=OSC(\x1b]), 4=SS3(\x1bO)
	doneCh             chan struct{}
	ctx                context.Context
	cancel             context.CancelFunc

	evInitOnce sync.Once
	evStopOnce sync.Once
	evStopCh   chan struct{}
	evMu       sync.RWMutex
	evClosed   bool
	ctrlEvCh   chan AgentEvent
	ctrlEvDone chan struct{}
}

var ptyUUIDRe = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

func startPTYSession(spec RunSpec, emit func(AgentEvent)) (SessionHandle, error) {
	cols, rows := 120, 36
	resumeID := strings.TrimSpace(spec.ResumeSessionID)
	opts, preSID, err := BuildPTYLaunchOptions(spec, resumeID, cols, rows)
	if err != nil {
		return nil, err
	}
	launchedAt := time.Now()
	tailer := newLocalTranscriptTailer(spec.StationID, spec.TaskID, spec.WorkDir, preSID, launchedAt)
	// Synchronously snapshot pre-existing transcript files OR prime resume byte offset BEFORE launching the CLI!
	tailer.PrepareBeforeStart(resumeID != "")

	initialPrompt := spec.Prompt
	if resumeID != "" {
		initialPrompt = strings.TrimSpace(spec.ResumePrompt)
	}
	hasInitialPrompt := strings.TrimSpace(initialPrompt) != ""
	// Codex CLI on Windows ConPTY (crossterm/ratatui) can drop VT200 bracketed-paste stdin on startup,
	// whereas passing [PROMPT] as the native positional CLI argument starts the turn reliably at t=0.
	promptPassedViaArg := false
	if spec.StationID == domain.StationCodex && hasInitialPrompt && len(initialPrompt) < 12000 {
		opts.Args = append(opts.Args, initialPrompt)
		promptPassedViaArg = true
	}

	proc, err := pty.Start(opts)
	if err != nil {
		return nil, fmt.Errorf("启动 %s 原生终端失败: %w", spec.StationID, err)
	}

	sessCtx, sessCancel := context.WithCancel(context.Background())
	s := &ptySession{
		spec:              spec,
		emit:              emit,
		proc:              proc,
		ring:              pty.NewRingBuffer(512 * 1024),
		vt:                pty.NewVTScreen(cols, rows, 600),
		tailer:            tailer,
		ctx:               sessCtx,
		cancel:            sessCancel,
		runID:             spec.RunID,
		sessionID:         preSID,
		cols:              cols,
		rows:              rows,
		alive:             true,
		turnActive:        hasInitialPrompt,
		lastOutputAt:      launchedAt,
		lastTurnStartedAt: launchedAt,
		seenMilestones:    map[string]bool{},
		doneCh:            make(chan struct{}),
		screenNotify:      make(chan struct{}, 1),
		syncNotify:        make(chan struct{}, 1),
		evStopCh:          make(chan struct{}),
		ctrlEvCh:          make(chan AgentEvent, 256),
		ctrlEvDone:        make(chan struct{}),
	}

	go func() {
		defer close(s.ctrlEvDone)
		for ev := range s.ctrlEvCh {
			s.emit(ev)
		}
	}()

	if preSID != "" {
		s.emitEvent(AgentEvent{Kind: EventSessionID, SessionID: preSID})
	}
	if promptPassedViaArg {
		trimmedPrompt := strings.TrimSpace(initialPrompt)
		s.mu.Lock()
		s.recordSentUserLocked(trimmedPrompt, launchedAt)
		s.mu.Unlock()
		if resumeID == "" {
			s.emitEvent(AgentEvent{
				Kind: EventStep,
				Step: &domain.StepEvent{
					TaskID:    s.spec.TaskID,
					RunID:     s.currentRunID(),
					Timestamp: time.Now().Local().Format("15:04:05"),
					Kind:      "USER",
					Title:     truncateMarkdown(trimmedPrompt, 4000),
					Raw:       trimmedPrompt,
					CreatedAt: time.Now().UTC(),
				},
			})
		}
		initialPrompt = ""
	}

	go s.run(initialPrompt, resumeID != "")
	return s, nil
}

func (s *ptySession) ctrlStopChan() chan struct{} {
	s.evInitOnce.Do(func() {
		if s.evStopCh == nil {
			s.evStopCh = make(chan struct{})
		}
	})
	return s.evStopCh
}

func (s *ptySession) closeCtrlEvents() {
	stopCh := s.ctrlStopChan()
	// Signal all blocked emitEvent senders before taking the write lock so shutdown can never
	// deadlock even when ctrlEvCh is full and no consumer is draining it.
	s.evStopOnce.Do(func() {
		close(stopCh)
	})
	s.evMu.Lock()
	if !s.evClosed {
		s.evClosed = true
		if s.ctrlEvCh != nil {
			close(s.ctrlEvCh)
		}
	}
	s.evMu.Unlock()
	if s.ctrlEvDone != nil {
		<-s.ctrlEvDone
	}
}

func (s *ptySession) emitEvent(ev AgentEvent) {
	if ev.RunID == "" {
		ev.RunID = s.currentRunID()
	}
	if ev.Kind == EventPtyChunk {
		if s.emit != nil {
			s.emit(ev)
		}
		return
	}
	if s.ctrlEvCh == nil {
		return
	}
	stopCh := s.ctrlStopChan()
	var ctxDone <-chan struct{}
	if s.ctx != nil {
		ctxDone = s.ctx.Done()
	}
	s.evMu.RLock()
	defer s.evMu.RUnlock()
	if s.evClosed {
		return
	}
	select {
	case <-stopCh:
		return
	default:
	}
	if ev.Kind == EventTermScreen {
		select {
		case s.ctrlEvCh <- ev:
		default:
		}
		return
	}
	select {
	case s.ctrlEvCh <- ev:
	case <-stopCh:
	case <-ctxDone:
	}
}

// Detachable returns false because StarHelm itself hosts the ConPTY/PTY process tree;
// on StarHelm exit, PrepareQuit calls GracefulQuit to cleanly close the child process while keeping SessionID.
func (s *ptySession) Detachable() bool { return false }

func (s *ptySession) SessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID
}

func (s *ptySession) IsAlive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.alive && !s.aborted && !s.quitting
}

func (s *ptySession) IsTurnActive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turnActive
}

func (s *ptySession) triggerSyncPoll() {
	if s.syncNotify == nil {
		return
	}
	select {
	case s.syncNotify <- struct{}{}:
	default:
	}
}

func (s *ptySession) SetRunID(runID string) {
	s.mu.Lock()
	s.runID = runID
	s.mu.Unlock()
}

func (s *ptySession) ReplaySnapshot() ([]byte, uint64, int, int) {
	data, seq := s.ring.Snapshot()
	s.mu.Lock()
	cols, rows := s.cols, s.rows
	s.mu.Unlock()
	return data, seq, cols, rows
}

func (s *ptySession) PlainScreen() string {
	s.mu.Lock()
	snap := s.lastScreenSnapshot
	s.mu.Unlock()
	if snap != "" && !isOrcaTUIPickerScreen(snap) {
		return snap
	}
	return s.vt.PlainText(500)
}

func (s *ptySession) Resize(cols, rows int) error {
	if cols < 20 {
		cols = 20
	}
	if rows < 6 {
		rows = 6
	}
	s.mu.Lock()
	if !s.alive {
		s.mu.Unlock()
		return pty.ErrClosed
	}
	s.cols = cols
	s.rows = rows
	s.mu.Unlock()
	s.vt.Resize(cols, rows)
	return s.proc.Resize(cols, rows)
}

func (s *ptySession) WriteRaw(data []byte) error {
	if len(data) == 0 {
		return nil
	}
	s.mu.Lock()
	if !s.alive {
		s.mu.Unlock()
		return pty.ErrClosed
	}
	now := time.Now()
	shouldEmitActive := false
	shouldWakeSync := false
	isTier1 := SupportsTier1Transcript(s.spec.StationID)
	// Track typed/pasted non-escape characters across ALL native PTY stations (including Tier-1 Claude/Codex/Agy)
	// so submitting a real prompt directly inside xterm.js immediately transitions StatusReview/Paused -> StatusRunning
	// without waiting for CLI disk flush + transcript polling, while ignoring empty Enter, arrow/menu keys, and /commands!
	for _, b := range data {
		switch s.rawEscState {
		case 1: // After ESC
			switch b {
			case '[':
				s.rawEscState = 2 // CSI sequence (e.g. arrows \x1b[A, bracketed paste \x1b[200~ / \x1b[201~)
			case ']':
				s.rawEscState = 3 // OSC sequence
			case 'O':
				s.rawEscState = 4 // SS3 sequence (e.g. F1-F4 / keypad)
			default:
				s.rawEscState = 0
			}
			continue
		case 2: // Inside CSI
			if b >= 0x40 && b <= 0x7e {
				s.rawEscState = 0
			}
			continue
		case 3: // Inside OSC (terminated by BEL 0x07 or ST)
			if b == 0x07 || b == '\\' {
				s.rawEscState = 0
			}
			continue
		case 4: // Inside SS3 (1 final byte)
			s.rawEscState = 0
			continue
		}

		switch b {
		case 0x03: // Ctrl+C interrupt
			s.rawLineBuf.Reset()
			if len(data) == 1 && s.turnActive {
				s.cancelRequestedAt = now
				s.cancelRetriedEsc = false
				s.steerGraceUntil = time.Time{}
				s.steerSubmittedAt = time.Time{}
				shouldWakeSync = true
			}
		case 0x1b: // ESC starts escape sequence or cancels active turn on standalone Esc
			if len(data) == 1 {
				s.rawLineBuf.Reset()
				if s.turnActive {
					s.cancelRequestedAt = now
					s.cancelRetriedEsc = false
					s.steerGraceUntil = time.Time{}
					s.steerSubmittedAt = time.Time{}
					shouldWakeSync = true
				}
			} else {
				s.rawEscState = 1
			}
		case '\r', '\n':
			line := strings.TrimSpace(s.rawLineBuf.String())
			s.rawLineBuf.Reset()
			if line != "" && strings.HasPrefix(line, "/") && !strings.EqualFold(line, "/clear") {
				s.lastSlashCmdAt = now
				s.lastSlashMainHash = s.lastScreenMainHash
			} else if line != "" && !strings.HasPrefix(line, "/") {
				s.lastSlashCmdAt = time.Time{}
				s.cancelRequestedAt = time.Time{}
				s.recordSentUserLocked(line, now)
				shouldWakeSync = true
				if !s.turnActive {
					s.turnActive = true
					s.lastTurnStartedAt = now
					s.turnOutputBytes = 0
					s.steerGraceUntil = time.Time{}
					s.steerSubmittedAt = time.Time{}
					s.steerRetriedEnter = false
					if isTier1 {
						s.optimisticTurnAt = now
					}
					shouldEmitActive = true
				} else {
					s.steerSubmittedAt = now
					s.steerGraceUntil = now.Add(15 * time.Second)
					s.steerRetriedEnter = false
				}
			}
		case 0x15: // Ctrl+U clears typed line
			s.rawLineBuf.Reset()
		case 0x7f, 0x08: // Backspace
			cur := s.rawLineBuf.String()
			if runes := []rune(cur); len(runes) > 0 {
				s.rawLineBuf.Reset()
				s.rawLineBuf.WriteString(string(runes[:len(runes)-1]))
			}
		default:
			if b >= 0x20 && s.rawLineBuf.Len() < 1024 {
				s.rawLineBuf.WriteByte(b)
			}
		}
	}
	s.mu.Unlock()
	if shouldEmitActive {
		s.emitEvent(AgentEvent{Kind: EventTurnActive})
	}
	if shouldWakeSync {
		s.triggerSyncPoll()
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.proc.Write(data)
	return err
}

func (s *ptySession) triggerScreenRefresh() {
	if s.screenNotify == nil {
		return
	}
	select {
	case s.screenNotify <- struct{}{}:
	default:
	}
}

func (s *ptySession) SendTerminalInput(_ context.Context, text string, enter, interrupt, raw bool) error {
	return s.sendTerminalInputInternal(text, enter, interrupt, raw, false)
}

func (s *ptySession) SendTerminalInputImmediate(_ context.Context, text string, enter, interrupt, raw bool) error {
	return s.sendTerminalInputInternal(text, enter, interrupt, raw, true)
}

func (s *ptySession) sendTerminalInputInternal(text string, enter, interrupt, raw, immediate bool) error {
	s.mu.Lock()
	wasTurnActive := s.turnActive
	isAgy := s.spec.StationID == domain.StationAgy
	s.mu.Unlock()

	var err error
	if interrupt {
		err = s.WriteRaw([]byte{0x03})
	} else if raw {
		err = s.WriteRaw([]byte(text))
	} else {
		err = s.sendFormattedPrompt(text, enter)
	}
	if err == nil {
		trimText := strings.TrimSpace(text)
		if immediate && enter && !raw && !interrupt && trimText != "" && !strings.HasPrefix(trimText, "/") && (wasTurnActive || isAgy) {
			s.maybeFlushPTYImmediateSend(isAgy)
		}
		s.triggerScreenRefresh()
	}
	return err
}

func (s *ptySession) maybeFlushPTYImmediateSend(isAgy bool) {
	subAgent := ""
	if isAgy {
		subAgent = "antigravity"
	}
	for attempt := 0; attempt < 2; attempt++ {
		if attempt == 0 {
			time.Sleep(180 * time.Millisecond)
		} else {
			time.Sleep(220 * time.Millisecond)
		}
		scr := s.PlainScreen()
		lines := strings.Split(scr, "\n")
		if !orcaScreenHasAltMQueuedItem(lines, subAgent) {
			if attempt == 0 && isAgy {
				continue
			}
			return
		}
		if err := s.WriteRaw([]byte("\x1bm")); err != nil {
			return
		}
		time.Sleep(220 * time.Millisecond)
		if orcaScreenShowsAltMImmediateHint(strings.Split(s.PlainScreen(), "\n")) {
			_ = s.WriteRaw([]byte("\x1bm"))
		}
		return
	}
}

func (s *ptySession) SendInput(_ context.Context, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	return s.sendFormattedPrompt(text, true)
}

func (s *ptySession) SendInputImmediate(_ context.Context, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	return s.sendTerminalInputInternal(text, true, false, false, true)
}

func (s *ptySession) sendFormattedPrompt(text string, enter bool) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.Lock()
	if !s.alive {
		s.mu.Unlock()
		return pty.ErrClosed
	}
	lastSubmit := s.lastPromptSubmitAt
	trimmed := strings.TrimSpace(text)
	isSlash := strings.HasPrefix(trimmed, "/")
	s.mu.Unlock()

	// Enforce minimum inter-send cooldown on ConPTY so back-to-back sends never coalesce inside TUI paste-burst windows.
	if enter && !lastSubmit.IsZero() {
		if wait := 180*time.Millisecond - time.Since(lastSubmit); wait > 0 {
			time.Sleep(wait)
		}
	}

	now := time.Now()
	shouldEmitActive := false
	s.mu.Lock()
	if !s.alive {
		s.mu.Unlock()
		return pty.ErrClosed
	}
	if enter && trimmed != "" && isSlash && !strings.EqualFold(trimmed, "/clear") {
		s.lastSlashCmdAt = now
		s.lastSlashMainHash = s.lastScreenMainHash
	}
	if enter && trimmed != "" && !isSlash {
		s.lastSlashCmdAt = time.Time{}
		s.recordSentUserLocked(trimmed, now)
		s.optimisticTurnAt = time.Time{}
		if !s.turnActive {
			s.turnActive = true
			s.lastTurnStartedAt = now
			s.turnOutputBytes = 0
			s.steerGraceUntil = time.Time{}
			s.steerSubmittedAt = time.Time{}
			s.steerRetriedEnter = false
			shouldEmitActive = true
		} else {
			// Mid-turn follow-up: arm steer grace so Turn 1 completing doesn't freeze Turn 2!
			s.steerSubmittedAt = now
			s.steerGraceUntil = now.Add(15 * time.Second)
			s.steerRetriedEnter = false
		}
	}
	s.mu.Unlock()

	if shouldEmitActive {
		s.emitEvent(AgentEvent{Kind: EventTurnActive})
		s.triggerSyncPoll()
	}

	// Use Bracketed Paste (\x1b[200~...\x1b[201~) for multi-line prompts AND non-slash natural-language prompts
	// (leaving short interactive answers like y/n/1 and /commands raw) with a safe ConPTY settle delay before \r.
	// On Windows ConPTY, Codex (crossterm/ratatui) ignores VT200 bracketed paste markers, so send flattened plain UTF-8 text.
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	isMultiLine := strings.Contains(normalized, "\n")
	isCodexWin := s.spec.StationID == domain.StationCodex && runtime.GOOS == "windows"
	if isCodexWin && isMultiLine {
		normalized = strings.Join(strings.Fields(normalized), " ")
		isMultiLine = false
	}
	useBracketed := !isCodexWin && (isMultiLine || (!isSlash && len([]rune(trimmed)) >= 6))
	if useBracketed && normalized != "" {
		payload := "\x1b[200~" + normalized + "\x1b[201~"
		if _, err := s.proc.Write([]byte(payload)); err != nil {
			return err
		}
		if enter {
			delay := 140 * time.Millisecond
			if isMultiLine || len(normalized) > 256 {
				delay = 190 * time.Millisecond
			}
			time.Sleep(delay)
			if _, err := s.proc.Write([]byte("\r")); err != nil {
				return err
			}
		}
	} else {
		if normalized != "" {
			if _, err := s.proc.Write([]byte(normalized)); err != nil {
				return err
			}
		}
		if enter {
			time.Sleep(110 * time.Millisecond)
			if _, err := s.proc.Write([]byte("\r")); err != nil {
				return err
			}
		}
	}
	if enter {
		s.mu.Lock()
		s.lastPromptSubmitAt = time.Now()
		s.mu.Unlock()
	}
	return nil
}

func (s *ptySession) DrainPendingPrompts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pendingFollowUps) == 0 {
		return nil
	}
	out := append([]string(nil), s.pendingFollowUps...)
	s.pendingFollowUps = nil
	return out
}

func (s *ptySession) Abort() error {
	s.mu.Lock()
	if s.aborted {
		s.mu.Unlock()
		return nil
	}
	s.aborted = true
	s.alive = false
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	_ = s.proc.GracefulStop(800 * time.Millisecond)
	return nil
}

func (s *ptySession) Detach() error {
	// StarHelm-managed PTY cannot survive StarHelm exit; treat Detach as graceful shutdown.
	return s.GracefulQuit()
}

func (s *ptySession) GracefulQuit() error {
	s.mu.Lock()
	if s.quitting || s.aborted {
		s.mu.Unlock()
		return nil
	}
	s.quitting = true
	s.alive = false
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	_ = s.proc.GracefulStop(1500 * time.Millisecond)
	return nil
}

func (s *ptySession) isStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.aborted || s.quitting
}

func (s *ptySession) currentRunID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runID
}

const (
	terminalQueryTailBytes = 8
	maxRawPendingBytes     = 2 << 20
)

var (
	termQueryCPR   = []byte("\x1b[6n")
	termReplyCPR   = []byte("\x1b[1;1R")
	termQueryOSC11 = []byte("\x1b]11;?")
	termReplyOSC11 = []byte("\x1b]11;rgb:0d0d/1111/1717\x1b\\")
	termQueryOSC10 = []byte("\x1b]10;?")
	termReplyOSC10 = []byte("\x1b]10;rgb:e6e6/eded/f3f3\x1b\\")
)

// scanTerminalQueries scans chunk (with an up-to-8-byte cross-chunk overlap tail) for standard terminal
// capability/cursor queries (CPR \x1b[6n, OSC 11/10 color queries). Matches completed strictly inside tail
// are ignored so boundary-adjacent queries are always detected and answered exactly once.
func scanTerminalQueries(tail, chunk []byte) (replies [][]byte, nextTail []byte) {
	tailLen := len(tail)
	totalLen := tailLen + len(chunk)
	if totalLen == 0 {
		return nil, nil
	}

	if len(chunk) > 0 && (bytes.IndexByte(chunk, 0x1b) >= 0 || bytes.IndexByte(tail, 0x1b) >= 0) {
		combined := make([]byte, totalLen)
		copy(combined, tail)
		copy(combined[tailLen:], chunk)

		const maxQueryLen = 6
		pos := 0
		if tailLen >= maxQueryLen {
			pos = tailLen - (maxQueryLen - 1)
		}
		for pos < len(combined) {
			rel := bytes.IndexByte(combined[pos:], 0x1b)
			if rel < 0 {
				break
			}
			idx := pos + rel
			rest := combined[idx:]
			switch {
			case bytes.HasPrefix(rest, termQueryCPR):
				if idx+len(termQueryCPR) > tailLen {
					replies = append(replies, termReplyCPR)
				}
				pos = idx + len(termQueryCPR)
			case bytes.HasPrefix(rest, termQueryOSC11):
				if idx+len(termQueryOSC11) > tailLen {
					replies = append(replies, termReplyOSC11)
				}
				pos = idx + len(termQueryOSC11)
			case bytes.HasPrefix(rest, termQueryOSC10):
				if idx+len(termQueryOSC10) > tailLen {
					replies = append(replies, termReplyOSC10)
				}
				pos = idx + len(termQueryOSC10)
			default:
				pos = idx + 1
			}
		}
	}

	keep := totalLen
	if keep > terminalQueryTailBytes {
		keep = terminalQueryTailBytes
	}
	nextTail = make([]byte, keep)
	if len(chunk) >= keep {
		copy(nextTail, chunk[len(chunk)-keep:])
	} else {
		fromTail := keep - len(chunk)
		copy(nextTail, tail[tailLen-fromTail:])
		copy(nextTail[fromTail:], chunk)
	}
	return replies, nextTail
}

// appendCappedPending appends chunk to dst while capping the buffer at limit newest bytes
// (never aliasing chunk) so noisy subprocess output cannot spike desktop RAM.
func appendCappedPending(dst, chunk []byte, limit int) []byte {
	if limit <= 0 {
		return nil
	}
	if len(chunk) >= limit {
		out := make([]byte, limit)
		copy(out, chunk[len(chunk)-limit:])
		return out
	}
	total := len(dst) + len(chunk)
	if total <= limit {
		return append(dst, chunk...)
	}
	drop := total - limit
	keepDst := len(dst) - drop
	if cap(dst) > limit*2 {
		out := make([]byte, limit)
		copy(out, dst[drop:])
		copy(out[keepDst:], chunk)
		return out
	}
	copy(dst, dst[drop:])
	return append(dst[:keepDst], chunk...)
}

func (s *ptySession) run(initialPrompt string, isResume bool) {
	defer close(s.doneCh)
	defer s.closeCtrlEvents()
	defer func() { _ = s.proc.Close() }()

	// 1. Strictly ordered PTY byte reader: single FIFO pending buffer + 16ms frame-paced flush (zero out-of-order chunks!)
	// Dispatch CPR/OSC auto-replies asynchronously through a bounded channel + writeMu so the stdout reader
	// never blocks on child stdin and never interleaves mid-bracketed-paste writes.
	autoReplyCh := make(chan []byte, 32)
	go func() {
		var ctxDone <-chan struct{}
		if s.ctx != nil {
			ctxDone = s.ctx.Done()
		}
		for {
			select {
			case <-ctxDone:
				return
			case reply, ok := <-autoReplyCh:
				if !ok {
					return
				}
				if s.isStopped() {
					return
				}
				s.writeMu.Lock()
				if !s.isStopped() {
					_, _ = s.proc.Write(reply)
				}
				s.writeMu.Unlock()
			}
		}
	}()
	enqueueAutoReply := func(resp []byte) {
		select {
		case autoReplyCh <- resp:
		default:
		}
	}

	var rawMu sync.Mutex
	var rawPending []byte
	rawNotify := make(chan struct{}, 1)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		defer close(autoReplyCh)
		buf := make([]byte, 8192)
		var queryTail []byte
		for {
			n, err := s.proc.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				// Auto-respond to standard terminal capability/cursor queries (CPR \x1b[6n, OSC 10/11 color queries)
				// across chunk boundaries so TUIs like Codex (ratatui/crossterm) never stall on Windows ConPTY.
				var replies [][]byte
				replies, queryTail = scanTerminalQueries(queryTail, chunk)
				for _, reply := range replies {
					enqueueAutoReply(reply)
				}
				rawMu.Lock()
				rawPending = appendCappedPending(rawPending, chunk, maxRawPendingBytes)
				big := len(rawPending) >= 16*1024
				rawMu.Unlock()
				if big {
					select {
					case rawNotify <- struct{}{}:
					default:
					}
				}
			}
			if err != nil {
				select {
				case rawNotify <- struct{}{}:
				default:
				}
				return
			}
		}
	}()

	// 2. Prompt delivery goroutine (waits for CLI TUI boot banner to settle before pasting initialPrompt)
	if strings.TrimSpace(initialPrompt) != "" {
		go s.deliverInitialPrompt(initialPrompt, isResume)
	}

	// 3. Process wait goroutine
	exitCh := make(chan int, 1)
	go func() {
		code, _ := s.proc.Wait()
		exitCh <- code
	}()

	frameTicker := time.NewTicker(16 * time.Millisecond)
	defer frameTicker.Stop()
	syncTicker := time.NewTicker(100 * time.Millisecond)
	defer syncTicker.Stop()
	screenTicker := time.NewTicker(400 * time.Millisecond)
	defer screenTicker.Stop()

	var lastPollOutputAt time.Time
	var lastIdlePollAt time.Time
	var lastScreenOutputAt time.Time
	var lastScreenCheckAt time.Time
	screenDirty := false

	flushPending := func() bool {
		rawMu.Lock()
		if len(rawPending) == 0 {
			rawMu.Unlock()
			return false
		}
		batch := rawPending
		rawPending = nil
		rawMu.Unlock()

		_ = s.ring.Write(batch)
		s.vt.Write(batch)
		now := time.Now()
		s.mu.Lock()
		s.lastOutputAt = now
		s.turnOutputBytes += int64(len(batch))
		s.mu.Unlock()
		screenDirty = true
		return true
	}

	maybeFlushLiveScreen := func() {
		if !screenDirty || s.isStopped() {
			return
		}
		if !lastScreenCheckAt.IsZero() && time.Since(lastScreenCheckAt) < 16*time.Millisecond {
			return
		}
		screenDirty = false
		s.mu.Lock()
		lastScreenOutputAt = s.lastOutputAt
		s.mu.Unlock()
		lastScreenCheckAt = time.Now()
		s.persistScreenSnapshot(false)
	}

	for {
		select {
		case <-rawNotify:
			flushPending()
			maybeFlushLiveScreen()

		case <-frameTicker.C:
			flushPending()
			maybeFlushLiveScreen()

		case <-s.syncNotify:
			flushPending()
			maybeFlushLiveScreen()
			if s.isStopped() {
				continue
			}
			s.mu.Lock()
			lastPollOutputAt = s.lastOutputAt
			s.mu.Unlock()
			lastIdlePollAt = time.Now()
			s.pollDualViewChannels(isResume)

		case <-syncTicker.C:
			flushPending()
			maybeFlushLiveScreen()
			if s.isStopped() {
				continue
			}
			s.mu.Lock()
			isActive := s.turnActive
			outAt := s.lastOutputAt
			s.mu.Unlock()
			if !isActive && outAt.Equal(lastPollOutputAt) && time.Since(lastIdlePollAt) < 2*time.Second {
				continue
			}
			lastPollOutputAt = outAt
			lastIdlePollAt = time.Now()
			s.pollDualViewChannels(isResume)

		case <-s.screenNotify:
			flushPending()
			if s.isStopped() {
				continue
			}
			screenDirty = false
			s.mu.Lock()
			lastScreenOutputAt = s.lastOutputAt
			s.mu.Unlock()
			lastScreenCheckAt = time.Now()
			s.persistScreenSnapshot(false)

		case <-screenTicker.C:
			if s.isStopped() {
				continue
			}
			s.mu.Lock()
			isActive := s.turnActive
			outAt := s.lastOutputAt
			s.mu.Unlock()
			// Zero-idle-waste guard: skip redundant VT/SSOT screen builds when no new PTY bytes arrived!
			if !screenDirty && outAt.Equal(lastScreenOutputAt) {
				minQuietCheck := time.Second
				if !isActive {
					minQuietCheck = 2 * time.Second
				}
				if !lastScreenCheckAt.IsZero() && time.Since(lastScreenCheckAt) < minQuietCheck {
					continue
				}
			}
			screenDirty = false
			lastScreenOutputAt = outAt
			lastScreenCheckAt = time.Now()
			s.persistScreenSnapshot(false)

		case code := <-exitCh:
			// Wait briefly for reader goroutine to drain all trailing ConPTY/PTY bytes to io.EOF before closing proc
			select {
			case <-readDone:
			case <-time.After(400 * time.Millisecond):
			}
			flushPending()
			// Final Tier-1 transcript poll so last assistant reply is never missed on clean exit
			if !s.isStopped() {
				s.pollDualViewChannels(isResume)
			}
			s.persistScreenSnapshot(true)

			s.mu.Lock()
			s.alive = false
			stopped := s.aborted || s.quitting
			wasActive := s.turnActive
			reply := s.lastReply
			s.turnActive = false
			s.mu.Unlock()

			if stopped {
				return
			}
			if code != 0 && wasActive {
				errMsg := fmt.Sprintf("%s 终端已退出（exit code %d）", s.spec.StationID, code)
				if cleanTail := extractCleanTailSummary(s.vt.TailLines(10)); cleanTail != "" {
					lines := strings.Split(cleanTail, "\n")
					if len(lines) > 3 {
						lines = lines[len(lines)-3:]
					}
					errMsg = truncateLine(strings.Join(lines, " · "), 220)
				}
				s.emitEvent(AgentEvent{Kind: EventFailed, Error: errMsg})
				return
			}
			if wasActive {
				if reply == "" {
					reply = extractCleanTailSummary(s.vt.TailLines(12))
				}
				s.emitEvent(AgentEvent{Kind: EventCompleted, Summary: reply})
			}
			return
		}
	}
}

// sleepCtx waits up to d unless s.ctx is cancelled (or session is stopped),
// returning false immediately when aborted/quit so background prompt delivery exits promptly.
func (s *ptySession) sleepCtx(d time.Duration) bool {
	if s.isStopped() {
		return false
	}
	if s.ctx == nil {
		timer := time.NewTimer(d)
		defer timer.Stop()
		<-timer.C
		return !s.isStopped()
	}
	if s.ctx.Err() != nil {
		return false
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-s.ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (s *ptySession) deliverInitialPrompt(prompt string, isResume bool) {
	// Wait until CLI prints its initial prompt/banner and goes quiet before pasting initialPrompt.
	bootStart := time.Now()
	maxWait := 8 * time.Second
	if s.spec.StationID == domain.StationClaude || s.spec.StationID == domain.StationAgy || s.spec.StationID == domain.StationCodex {
		maxWait = 12 * time.Second
	}
	sawOutput := false
	trustAccepts := 0
	for time.Since(bootStart) < maxWait {
		if s.isStopped() || !s.IsAlive() {
			return
		}
		s.mu.Lock()
		bytesOut := s.turnOutputBytes
		quietFor := time.Since(s.lastOutputAt)
		s.mu.Unlock()
		if bytesOut > 0 {
			sawOutput = true
		}
		tail := s.vt.TailLines(16)
		// Auto-confirm interactive folder/workspace/add-dir trust dialogs (e.g. Claude Code "Do you trust the files in this folder?"
		// and "--add-dir" confirmation) BEFORE sending the bracketed-paste prompt, otherwise leading ESC cancels and aborts.
		// Newer Claude Code puts "> No, exit" / "> No, start without it" FIRST, so inspect option order and send Down-Arrow before Enter.
		if sawOutput && trustAccepts < 3 && looksLikeWorkspaceTrustPrompt(tail) && quietFor >= 250*time.Millisecond {
			trustAccepts++
			if workspaceTrustNeedsDownArrow(tail) {
				_ = s.WriteRaw([]byte("\x1b[B"))
				if !s.sleepCtx(180 * time.Millisecond) {
					return
				}
			}
			_ = s.WriteRaw([]byte("\r"))
			s.mu.Lock()
			s.turnOutputBytes = 0
			s.mu.Unlock()
			sawOutput = false
			bootStart = time.Now()
			if !s.sleepCtx(500 * time.Millisecond) {
				return
			}
			continue
		}
		minReadyQuiet := 350 * time.Millisecond
		if s.spec.StationID == domain.StationCodex {
			minReadyQuiet = 600 * time.Millisecond
		}
		if sawOutput && !looksLikeWorkspaceTrustPrompt(tail) && (looksLikeInteractivePromptReady(tail) && quietFor >= minReadyQuiet) {
			break
		}
		if sawOutput && !looksLikeWorkspaceTrustPrompt(tail) && quietFor >= 1600*time.Millisecond && time.Since(bootStart) >= 1800*time.Millisecond {
			break
		}
		if !s.sleepCtx(150 * time.Millisecond) {
			return
		}
	}
	if s.isStopped() || !s.IsAlive() {
		return
	}
	s.mu.Lock()
	s.turnOutputBytes = 0
	s.mu.Unlock()
	_ = s.sendFormattedPrompt(prompt, true)
	// Suppress duplicate synthetic USER step on resume/rework (SendSteer/ReviewRework already persisted it!).
	if !isResume {
		s.emitEvent(AgentEvent{
			Kind: EventStep,
			Step: &domain.StepEvent{
				TaskID:    s.spec.TaskID,
				RunID:     s.currentRunID(),
				Timestamp: time.Now().Local().Format("15:04:05"),
				Kind:      "USER",
				Title:     truncateMarkdown(strings.TrimSpace(prompt), 4000),
				Raw:       strings.TrimSpace(prompt),
				CreatedAt: time.Now().UTC(),
			},
		})
	}
	// Post-send delivery guard: some TUIs (e.g. Codex splash on cold ConPTY) can drop the very first paste
	// if stdin isn't bound yet. If the screen still shows an idle placeholder prompt with almost no output after sending, retry up to twice.
	if !isResume {
		for _, retryWait := range []time.Duration{2400 * time.Millisecond, 3200 * time.Millisecond} {
			if !s.sleepCtx(retryWait) {
				return
			}
			if s.isStopped() || !s.IsAlive() {
				return
			}
			s.mu.Lock()
			outAfter := s.turnOutputBytes
			s.mu.Unlock()
			tailAfter := s.vt.TailLines(16)
			if outAfter < 80 && looksLikeEmptyIdlePrompt(tailAfter) && !looksLikeSplashLoading(tailAfter) {
				s.mu.Lock()
				s.turnOutputBytes = 0
				s.mu.Unlock()
				_ = s.sendFormattedPrompt(prompt, true)
			} else if outAfter >= 80 && !looksLikeEmptyIdlePrompt(tailAfter) {
				break
			}
		}
	}
}

func (s *ptySession) pollDualViewChannels(isResume bool) {
	runID := s.currentRunID()

	// Tier-1: Native Local JSONL Transcript Tailer (Claude Code / Codex / Antigravity)
	if SupportsTier1Transcript(s.spec.StationID) {
		delta := s.tailer.Poll(runID, isResume)
		if delta.SessionID != "" {
			s.mu.Lock()
			if s.sessionID == "" {
				s.sessionID = delta.SessionID
			}
			s.mu.Unlock()
			s.emitEvent(AgentEvent{Kind: EventSessionID, SessionID: delta.SessionID})
		}
		for _, st := range delta.Steps {
			if st.Kind == "USER" && s.isDuplicateRecentUserStep(st.Title) {
				continue
			}
			stepCopy := st
			s.emitEvent(AgentEvent{Kind: EventStep, Step: &stepCopy})
		}
		if len(delta.Steps) > 0 || delta.SessionID != "" {
			s.triggerScreenRefresh()
		}
		if len(delta.Steps) > 0 || delta.TurnStarted {
			s.mu.Lock()
			s.optimisticTurnAt = time.Time{}
			s.mu.Unlock()
		}
		if delta.LastReply != "" {
			s.mu.Lock()
			s.lastReply = delta.LastReply
			s.mu.Unlock()
		}
		if delta.TurnStarted {
			s.mu.Lock()
			wasIdle := !s.turnActive
			s.turnActive = true
			s.lastTurnStartedAt = time.Now()
			s.optimisticTurnAt = time.Time{}
			s.pendingBgDone = false
			s.pendingBgReply = ""
			s.pendingBgIdleSince = time.Time{}
			s.cancelRequestedAt = time.Time{}
			s.mu.Unlock()
			if wasIdle {
				s.emitEvent(AgentEvent{Kind: EventTurnActive})
			}
		}
		if delta.Interrupted {
			s.mu.Lock()
			wasActive := s.turnActive
			s.turnActive = false
			s.optimisticTurnAt = time.Time{}
			s.pendingBgDone = false
			s.pendingBgReply = ""
			s.pendingBgIdleSince = time.Time{}
			s.mu.Unlock()
			if wasActive {
				s.emitEvent(AgentEvent{Kind: EventPaused, Phase: "终端已中断，可继续"})
			}
		} else if delta.Failed {
			s.mu.Lock()
			wasActive := s.turnActive
			s.turnActive = false
			s.optimisticTurnAt = time.Time{}
			s.pendingBgDone = false
			s.pendingBgReply = ""
			s.pendingBgIdleSince = time.Time{}
			s.mu.Unlock()
			if wasActive {
				msg := delta.FailMsg
				if msg == "" {
					msg = fmt.Sprintf("%s 执行异常", s.spec.StationID)
				}
				s.emitEvent(AgentEvent{Kind: EventFailed, Error: msg})
			}
		} else if delta.TurnDone {
			// Check whether a mid-turn follow-up was just sent: if Turn 1 finished right after Send #2,
			// inspect the composer box for unsubmitted text (press \r once) and keep tracking Turn 2!
			tailLines := s.vt.TailLines(28)
			dirtyInput := orcaInputBoxDirtyContent(tailLines)
			s.mu.Lock()
			inSteerGrace := !s.steerGraceUntil.IsZero() && time.Now().Before(s.steerGraceUntil)
			sentText := s.latestSentUserLocked()
			sentRecently := !s.steerSubmittedAt.IsZero() && time.Since(s.steerSubmittedAt) < 2*time.Second
			needRetryEnter := inSteerGrace && !s.steerRetriedEnter && dirtyInput != "" && sentText != "" && orcaDirtyMatchesSent(dirtyInput, sentText)
			if needRetryEnter {
				s.steerRetriedEnter = true
				s.steerGraceUntil = time.Now().Add(12 * time.Second)
				s.mu.Unlock()
				go func() {
					_ = s.WriteRaw([]byte("\r"))
				}()
				return
			}
			if inSteerGrace && (sentRecently || orcaScreenHasQueuedMessages(tailLines)) {
				// Turn 1 finished while Turn 2 is queued or milliseconds after submit; keep turnActive for Turn 2.
				s.mu.Unlock()
				return
			}
			reply := s.lastReply
			if delta.LastReply != "" {
				reply = delta.LastReply
			}
			// Universal reactive-wakeup guard across Antigravity / Claude Code / Codex:
			// When an agent backgrounds a long-running shell/terminal or launches a subagent, it yields the
			// current turn with an interim progress message while background tasks remain active. Defer
			// EventCompleted until background work finishes and wakes up!
			if s.turnActive && !s.aborted && !s.quitting &&
				(delta.PendingBackgroundWork || orcaScreenShowsLiveExecution(tailLines)) {
				wasPending := s.pendingBgDone
				s.pendingBgDone = true
				s.pendingBgReply = reply
				s.pendingBgIdleSince = time.Time{}
				s.mu.Unlock()
				s.persistScreenSnapshot(false)
				if !wasPending {
					s.emitEvent(AgentEvent{Kind: EventHeartbeat, Phase: "等待后台任务完成…"})
				}
				return
			}
			wasActive := s.turnActive
			s.turnActive = false
			s.optimisticTurnAt = time.Time{}
			s.pendingBgDone = false
			s.pendingBgReply = ""
			s.pendingBgIdleSince = time.Time{}
			s.steerGraceUntil = time.Time{}
			s.steerSubmittedAt = time.Time{}
			s.steerRetriedEnter = false
			hadCP := s.waitingCheckpoint
			s.waitingCheckpoint = false
			s.lastCheckpointSig = ""
			s.activeCPID = ""
			s.mu.Unlock()
			if hadCP {
				s.emitEvent(AgentEvent{Kind: EventCheckpointCleared})
			}
			if wasActive {
				s.persistScreenSnapshot(true)
				s.emitEvent(AgentEvent{Kind: EventCompleted, Summary: reply})
			}
		}
	}

	// Tier-2: VT Screen Semantic & Checkpoint Scanner (all 5 stations for checkpoints; Cursor/dsh for steps & completion)
	tail := s.vt.TailLines(32)
	if len(tail) == 0 {
		return
	}
	s.mu.Lock()
	lastOutputAt := s.lastOutputAt
	quietFor := time.Since(lastOutputAt)
	turnActive := s.turnActive
	turnAge := time.Since(s.lastTurnStartedAt)
	turnBytes := s.turnOutputBytes
	lastReply := s.lastReply
	wasWaitingCP := s.waitingCheckpoint
	pendingBg := s.pendingBgDone
	cpScanSkip := wasWaitingCP && s.cpScanHasCache && !lastOutputAt.IsZero() &&
		lastOutputAt.Equal(s.cpScanLastOutputAt) && lastReply == s.cpScanLastReply
	cpScanPrevPath := s.cpScanFilePath
	cpScanPrevOff := s.cpScanTailerOffset
	s.mu.Unlock()

	// Settle a deferred background-task completion only after ALL live background indicators vanish
	// continuously for 4s without triggering a reactive wakeup TurnStarted.
	if pendingBg && turnActive && !wasWaitingCP {
		if orcaScreenShowsLiveExecution(tail) {
			s.mu.Lock()
			s.pendingBgIdleSince = time.Time{}
			s.mu.Unlock()
		} else {
			now := time.Now()
			var settle bool
			var reply string
			s.mu.Lock()
			if s.pendingBgDone && s.turnActive {
				if s.pendingBgIdleSince.IsZero() {
					s.pendingBgIdleSince = now
				} else if now.Sub(s.pendingBgIdleSince) >= 4*time.Second {
					settle = true
					reply = s.pendingBgReply
					if reply == "" {
						reply = s.lastReply
					}
					s.turnActive = false
					s.pendingBgDone = false
					s.pendingBgReply = ""
					s.pendingBgIdleSince = time.Time{}
					s.optimisticTurnAt = time.Time{}
				}
			}
			s.mu.Unlock()
			if settle {
				if s.tailer != nil {
					s.tailer.clearBgTasks()
				}
				s.persistScreenSnapshot(true)
				s.emitEvent(AgentEvent{Kind: EventCompleted, Summary: reply})
				return
			}
		}
	}

	// Opportunistic session UUID discovery from screen/title for stations that print it (e.g. Cursor / agy)
	if s.SessionID() == "" {
		if m := ptyUUIDRe.FindString(s.vt.Title()); m != "" {
			s.mu.Lock()
			s.sessionID = m
			s.mu.Unlock()
			s.tailer.SetSessionID(m)
			s.emitEvent(AgentEvent{Kind: EventSessionID, SessionID: m})
		}
	}

	// Interactive approval / question detection across ALL 5 CLI stations (100% unified with Orca):
	// enrich with full local JSONL transcript Context + untruncated Options + MultiSelect + stable activeCPID!
	minQuietForCP := 1500 * time.Millisecond
	if wasWaitingCP {
		// While already in a multi-question flow (e.g. Question 1/3 -> 2/3), refresh quickly as soon as next question settles
		minQuietForCP = 350 * time.Millisecond
	}
	if turnActive && quietFor >= minQuietForCP {
		curTFP := ""
		var curTailerOff int64
		if s.tailer != nil {
			curTFP = s.tailer.FilePath()
			curTailerOff = s.tailer.Offset()
		}
		// Fast path: while already waiting on an unchanged checkpoint (0 new PTY bytes, 0 new transcript bytes),
		// skip regex parsing and 512KB transcript tail re-reads completely (0 disk I/O, ~20 ns)!
		if cpScanSkip && curTFP == cpScanPrevPath && curTailerOff == cpScanPrevOff {
			// Nothing changed since the active checkpoint was emitted.
		} else {
			pq := parseOrcaTerminalQuestion(tail, lastReply)
			if pq.HasInteractiveMenu && len(pq.Options) >= 2 {
				wantQIdx := parseQuestionIndexHint(pq.Title, pq.Prompt)
				if curTFP != "" {
					if tq := extractTranscriptWaitingQuestionFromFile(curTFP, wantQIdx); tq.Prompt != "" || tq.Context != "" || len(tq.Options) > 0 {
						if len([]rune(tq.Context)) > len([]rune(pq.Context)) {
							pq.Context = tq.Context
						}
						if !pq.IsApproval {
							if tq.Prompt != "" && (pq.Prompt == "" || len([]rune(tq.Prompt)) >= len([]rune(pq.Prompt))-4) {
								pq.Prompt = tq.Prompt
							}
							if len(tq.Options) > 0 && (len(pq.Options) == 0 || len(tq.Options) >= len(pq.Options)) {
								pq.Options = tq.Options
							}
							if tq.MultiSelect {
								pq.MultiSelect = true
							}
							if tq.Title != "" && pq.Title == "" {
								pq.Title = tq.Title
							}
						}
					}
				}
				stationLabel := ptyStationDisplayName(s.spec.StationID)
				cpTitle := pq.Title
				if strings.HasPrefix(cpTitle, "Orca ") {
					cpTitle = stationLabel + strings.TrimPrefix(cpTitle, "Orca")
				}
				if cpTitle == "" {
					if pq.IsApproval {
						cpTitle = stationLabel + " 等待你确认授权"
					} else {
						cpTitle = stationLabel + " 等待你的确认"
					}
				}
				cpPrompt := pq.Prompt
				cpContext := strings.TrimSpace(pq.Context)
				if cpContext == "" && strings.TrimSpace(lastReply) != "" {
					cpContext = strings.TrimSpace(lastReply)
				}
				if cpContext == strings.TrimSpace(cpPrompt) {
					cpContext = ""
				}
				cpKind := "question"
				if pq.IsApproval {
					cpKind = "permission"
				}
				msFlag := "0"
				if pq.MultiSelect {
					msFlag = "1"
				}
				sig := cpKind + "|" + cpTitle + "|" + cpPrompt + "|" + cpContext + "|" + pq.Command + "|" + msFlag + "|" + strings.Join(pq.Options, "\x1f")
				s.mu.Lock()
				alreadySent := s.waitingCheckpoint && s.lastCheckpointSig == sig
				if !alreadySent {
					s.waitingCheckpoint = true
					s.lastCheckpointSig = sig
					if s.activeCPID == "" {
						s.activeCPID = "cp_" + uuid.NewString()[:8]
					}
				}
				s.cpScanLastOutputAt = lastOutputAt
				s.cpScanFilePath = curTFP
				s.cpScanTailerOffset = curTailerOff
				s.cpScanLastReply = lastReply
				s.cpScanWantQIdx = wantQIdx
				s.cpScanHasCache = true
				cpID := s.activeCPID
				s.mu.Unlock()
				if !alreadySent {
					s.emitEvent(AgentEvent{
						Kind: EventCheckpoint,
						Checkpoint: &domain.Checkpoint{
							ID:          cpID,
							TaskID:      s.spec.TaskID,
							RunID:       runID,
							Kind:        cpKind,
							Title:       cpTitle,
							Prompt:      cpPrompt,
							Context:     cpContext,
							Command:     pq.Command,
							Options:     pq.Options,
							MultiSelect: pq.MultiSelect,
							CreatedAt:   time.Now().UTC(),
						},
					})
					s.triggerScreenRefresh()
				}
			} else if wasWaitingCP {
				// Interactive menu disappeared after answering/skipping -> clear checkpoint cleanly
				s.mu.Lock()
				hadCP := s.waitingCheckpoint
				s.waitingCheckpoint = false
				s.lastCheckpointSig = ""
				s.activeCPID = ""
				s.cpScanHasCache = false
				s.mu.Unlock()
				if hadCP {
					s.emitEvent(AgentEvent{Kind: EventCheckpointCleared})
					s.triggerScreenRefresh()
				}
			}
		}
	} else if wasWaitingCP && quietFor < 500*time.Millisecond {
		// Check whether menu truly disappeared OUTSIDE s.mu so regex parsing never blocks WriteRaw/IsAlive!
		if pqNow := parseOrcaTerminalQuestion(tail, lastReply); !pqNow.HasInteractiveMenu {
			s.mu.Lock()
			hadCP := s.waitingCheckpoint
			s.waitingCheckpoint = false
			s.lastCheckpointSig = ""
			s.activeCPID = ""
			s.cpScanHasCache = false
			s.mu.Unlock()
			if hadCP {
				s.emitEvent(AgentEvent{Kind: EventCheckpointCleared})
				s.triggerScreenRefresh()
			}
		}
	}

	// Safety net for Tier-1 optimistic WriteRaw activation: if a local TUI dialog or aborted prompt never wrote
	// any transcript turn after 8s and the terminal returned quietly to its idle prompt, settle cleanly back to idle!
	if SupportsTier1Transcript(s.spec.StationID) {
		s.mu.Lock()
		optAt := s.optimisticTurnAt
		stillActive := s.turnActive
		waitCP := s.waitingCheckpoint
		s.mu.Unlock()
		if stillActive && !optAt.IsZero() && !waitCP && time.Since(optAt) >= 8*time.Second && quietFor >= 3*time.Second &&
			looksLikeTier2IdlePrompt(tail) && !orcaScreenShowsActiveWork(tail) {
			s.mu.Lock()
			if s.turnActive && !s.optimisticTurnAt.IsZero() {
				s.turnActive = false
				s.optimisticTurnAt = time.Time{}
				s.mu.Unlock()
				s.persistScreenSnapshot(true)
				s.emitEvent(AgentEvent{Kind: EventCompleted})
			} else {
				s.mu.Unlock()
			}
		}
	}

	// Universal screen-level interrupt settlement (crucial for Antigravity CLI whose transcript.jsonl
	// writes no event on Esc, as well as any CLI whose interrupt marker isn't emitted to JSONL):
	// when the terminal settles on an explicit interrupted idle screen or quiet idle after Esc/Ctrl+C,
	// transition cleanly out of StatusRunning into StatusPaused so the stop button clears immediately!
	{
		s.mu.Lock()
		stillActive := s.turnActive
		waitCP := s.waitingCheckpoint
		cancelAt := s.cancelRequestedAt
		cancelRetried := s.cancelRetriedEsc
		inSteer := !s.steerGraceUntil.IsZero() && time.Now().Before(s.steerGraceUntil)
		s.mu.Unlock()
		if stillActive && !waitCP && !inSteer {
			cancelRecent := !cancelAt.IsZero() && time.Since(cancelAt) <= 25*time.Second
			// If CLI missed the very first Esc during early turn startup, send one retry Esc after 1.5s.
			if cancelRecent && !cancelRetried && time.Since(cancelAt) >= 1500*time.Millisecond && orcaScreenShowsLiveExecution(tail) {
				s.mu.Lock()
				s.cancelRetriedEsc = true
				s.mu.Unlock()
				s.writeMu.Lock()
				_, _ = s.proc.Write([]byte{0x1b})
				s.writeMu.Unlock()
			}
			interruptedIdle := orcaScreenShowsInterruptedIdle(tail) && !orcaScreenShowsLiveExecution(tail) &&
				((cancelRecent && quietFor >= 350*time.Millisecond) || (!cancelRecent && turnAge >= 2500*time.Millisecond && quietFor >= 1500*time.Millisecond))
			quietCancelIdle := cancelRecent && quietFor >= 2500*time.Millisecond &&
				((looksLikeTier2IdlePrompt(tail) && !orcaScreenShowsLiveExecution(tail)) || time.Since(cancelAt) >= 3500*time.Millisecond)
			if interruptedIdle || quietCancelIdle {
				s.mu.Lock()
				if s.turnActive {
					s.turnActive = false
					s.optimisticTurnAt = time.Time{}
					s.cancelRequestedAt = time.Time{}
					s.cancelRetriedEsc = false
					s.mu.Unlock()
					s.persistScreenSnapshot(true)
					s.emitEvent(AgentEvent{Kind: EventPaused, Phase: "已停止本轮，可继续"})
					return
				}
				s.mu.Unlock()
			}
		}
	}

	// For stations without a Tier-1 JSONL transcript (Cursor, DeepSeek Harness), extract live TOOL steps and completion from VT screen
	if !SupportsTier1Transcript(s.spec.StationID) {
		for _, m := range extractOrcaMilestones(tail) {
			s.mu.Lock()
			seen := s.seenMilestones[m]
			if !seen {
				s.seenMilestones[m] = true
			}
			s.mu.Unlock()
			if !seen {
				s.emitEvent(AgentEvent{
					Kind: EventStep,
					Step: &domain.StepEvent{
						TaskID:    s.spec.TaskID,
						RunID:     runID,
						Timestamp: time.Now().Local().Format("15:04:05"),
						Kind:      "TOOL",
						Title:     m,
						CreatedAt: time.Now().UTC(),
					},
				})
			}
		}
		s.mu.Lock()
		curWaitingCP := s.waitingCheckpoint
		s.mu.Unlock()
		if turnActive && !curWaitingCP && turnBytes >= 64 && turnAge >= 5*time.Second && quietFor >= 4500*time.Millisecond &&
			looksLikeTier2IdlePrompt(tail) && !orcaScreenShowsLiveExecution(tail) {
			summary := extractCleanTailSummary(tail)
			s.mu.Lock()
			s.turnActive = false
			if summary != "" {
				s.lastReply = summary
			}
			s.mu.Unlock()
			if summary != "" {
				s.emitEvent(AgentEvent{
					Kind: EventStep,
					Step: &domain.StepEvent{
						TaskID:    s.spec.TaskID,
						RunID:     runID,
						Timestamp: time.Now().Local().Format("15:04:05"),
						Kind:      "OUT",
						Title:     truncateMarkdown(summary, 16000),
						Raw:       summary,
						CreatedAt: time.Now().UTC(),
					},
				})
			}
			s.persistScreenSnapshot(true)
			s.emitEvent(AgentEvent{Kind: EventCompleted, Summary: summary})
		}
	}
}

type ptyRecentUserStep struct {
	text string
	at   time.Time
}

func (s *ptySession) recordSentUserLocked(text string, now time.Time) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return
	}
	// Prune stale entries older than 20s and cap FIFO ring at 12 consecutive sends.
	cutoff := now.Add(-20 * time.Second)
	kept := s.recentSentUsers[:0]
	for _, it := range s.recentSentUsers {
		if it.at.After(cutoff) {
			kept = append(kept, it)
		}
	}
	kept = append(kept, ptyRecentUserStep{text: trimmed, at: now})
	if len(kept) > 12 {
		kept = kept[len(kept)-12:]
	}
	s.recentSentUsers = kept
}

func (s *ptySession) latestSentUserLocked() string {
	if len(s.recentSentUsers) == 0 {
		return ""
	}
	last := s.recentSentUsers[len(s.recentSentUsers)-1]
	if time.Since(last.at) > 20*time.Second {
		return ""
	}
	return last.text
}

func (s *ptySession) isDuplicateRecentUserStep(title string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := strings.TrimSpace(stripPastedContentTags(title))
	if a == "" || len(s.recentSentUsers) == 0 {
		return false
	}
	cutoff := time.Now().Add(-45 * time.Second)
	for i, it := range s.recentSentUsers {
		if it.at.Before(cutoff) {
			continue
		}
		b := strings.TrimSpace(stripPastedContentTags(it.text))
		if b != "" && (a == b || strings.HasPrefix(b, a) || strings.HasPrefix(a, b)) {
			s.recentSentUsers = append(s.recentSentUsers[:i], s.recentSentUsers[i+1:]...)
			return true
		}
	}
	return false
}

func ptyStationDisplayName(id domain.StationID) string {
	switch id {
	case domain.StationClaude:
		return "Claude Code"
	case domain.StationAgy:
		return "Antigravity"
	case domain.StationCodex:
		return "Codex"
	case domain.StationCursor:
		return "Cursor"
	case domain.StationDeepSeekHarness:
		return "DeepSeek"
	default:
		if s := strings.TrimSpace(string(id)); s != "" {
			return s
		}
		return "终端"
	}
}

func (s *ptySession) persistScreenSnapshot(force bool) {
	vtPlain := s.vt.PlainText(300)
	s.mu.Lock()
	sessCtx := s.ctx
	slashAt := s.lastSlashCmdAt
	slashHash := s.lastSlashMainHash
	prevMainHash := s.lastScreenMainHash
	prevDock := s.lastScreenDock
	s.mu.Unlock()
	if sessCtx == nil {
		sessCtx = context.Background()
	}

	var composed string
	var mainHash string
	var dockStr string
	var dockSafe bool
	inSlashWindow := !slashAt.IsZero() && time.Since(slashAt) < 18*time.Second
	if vtPlain != "" && isOrcaTUIPickerScreen(vtPlain) {
		// Active slash-command TUI picker (/mcp, /model, /resume...) -> render directly as live overlay!
		composed = vtPlain
	} else if tfp := s.tailer.FilePath(); tfp != "" {
		// Transcript-First SSOT (identical to Orca): pure structured JSONL conversation body + single-frame live VT dock!
		if ssotScr, mHash, dStr, dSafe, ok := ResolveOrcaTranscriptScreenByPathParts(sessCtx, s.spec.TaskID, tfp, vtPlain); ok && ssotScr != "" {
			if inSlashWindow && mHash == slashHash && vtPlain != "" {
				// Non-picker local slash command output (/status, /help, /cost, /context) prints only to VT, not JSONL!
				composed = vtPlain
			} else {
				if mHash != "" && mHash != slashHash && !slashAt.IsZero() {
					s.mu.Lock()
					s.lastSlashCmdAt = time.Time{}
					s.mu.Unlock()
				}
				// Fast zero-alloc skip ONLY when dockSafe=true (no unflushed streaming prose outside mHash/dStr)
				// and both mainHash and live dock string are completely identical!
				if !force && dSafe && mHash != "" && mHash == prevMainHash && dStr == prevDock {
					return
				}
				composed = ssotScr
				mainHash = mHash
				dockStr = dStr
				dockSafe = dSafe
			}
		} else if prevMainHash != "" && !inSlashWindow {
			// Guard against transient Windows file-lock / atomic-rewrite misses on JSONL transcripts:
			// keep the previously rendered SSOT conversation intact instead of flashing boot/VT text with ReplaceScreen=true.
			return
		}
	}
	if composed == "" && SupportsTier1Transcript(s.spec.StationID) && !inSlashWindow {
		if bootScr, bDock, bSafe, ok := composeTier1BootSSOTScreen(s.spec.Prompt, vtPlain); ok {
			// Resumed Tier-1 session waiting for its JSONL transcript to bind: never clobber existing history with a 1-line boot frame.
			if strings.TrimSpace(s.spec.ResumeSessionID) != "" {
				return
			}
			composed = bootScr
			dockStr = bDock
			dockSafe = bSafe
		}
	}
	if composed == "" {
		composed = vtPlain
	}
	if composed == "" {
		return
	}
	s.mu.Lock()
	unchanged := !force && composed == s.lastScreenSnapshot && mainHash == s.lastScreenMainHash && dockStr == s.lastScreenDock
	if !unchanged {
		s.lastScreenSnapshot = composed
		s.lastScreenMainHash = mainHash
		s.lastScreenDock = dockStr
	}
	s.mu.Unlock()
	if unchanged {
		return
	}
	var summary string
	if vtPlain != "" {
		summary = extractOrcaCurrentActivity(strings.Split(vtPlain, "\n"))
	}
	replaceScreen := mainHash != "" || strings.TrimSpace(s.spec.ResumeSessionID) == ""
	s.emitEvent(AgentEvent{
		Kind:          EventTermScreen,
		Screen:        composed,
		MainHash:      mainHash,
		DockScreen:    dockStr,
		DockOnlySafe:  dockSafe,
		ReplaceScreen: replaceScreen,
		PrependScroll: false,
		Summary:       summary,
	})
}

func composeTier1BootSSOTScreen(prompt, vtPlain string) (string, string, bool, bool) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return "", "", false, false
	}
	if vtPlain != "" {
		lines := strings.Split(vtPlain, "\n")
		if isOrcaTUIPickerScreen(vtPlain) || looksLikeWorkspaceTrustPrompt(lines) {
			return "", "", false, false
		}
		if q := parseOrcaTerminalQuestion(lines, ""); q.HasInteractiveMenu || q.IsApproval {
			return "", "", false, false
		}
		low := strings.ToLower(vtPlain)
		if strings.Contains(low, "not logged in") || strings.Contains(low, "sign in") || strings.Contains(low, "please run /login") || strings.Contains(low, "api key") {
			return "", "", false, false
		}
	}
	var pLines []string
	for i, ln := range strings.Split(prompt, "\n") {
		if i == 0 {
			pLines = append(pLines, "> "+strings.TrimRight(ln, "\r"))
		} else {
			pLines = append(pLines, "  "+strings.TrimRight(ln, "\r"))
		}
	}
	mainStr := preformatOrcaTranscriptMain(pLines)
	if mainStr == "" {
		return "", "", false, false
	}
	// Attach only the single-frame live activity spinner/footer dock (never raw TUI boot chrome).
	var curMain, curFooter []string
	if vtPlain != "" {
		curLines := stripOrcaExitedResumeNoticeLines(strings.Split(vtPlain, "\n"))
		curMain, curFooter = splitOrcaScreenFooter(curLines)
	}
	trailingLive := extractOrcaTrailingLiveStatus(curMain)
	cleanFooter := cleanOrcaSingleFrameFooter(curFooter)
	tailLines := make([]string, 0, len(trailingLive)+len(cleanFooter)+1)
	if len(trailingLive) > 0 {
		tailLines = append(tailLines, "")
		tailLines = append(tailLines, trailingLive...)
	}
	if len(cleanFooter) > 0 {
		tailLines = append(tailLines, cleanFooter...)
	}
	tailStr := formatOrcaTranscriptScreen(tailLines)
	if tailStr == "" {
		return mainStr, "", true, true
	}
	safe := isDockOnlySafeLines(trailingLive) && isDockOnlySafeLines(cleanFooter)
	if len(trailingLive) > 0 {
		return mainStr + "\n\n" + tailStr, tailStr, safe, true
	}
	return mainStr + "\n" + tailStr, tailStr, safe, true
}

func looksLikeTier2IdlePrompt(tail []string) bool {
	if len(tail) == 0 {
		return false
	}
	check := tail
	if len(check) > 6 {
		check = check[len(check)-6:]
	}
	// Reject if active spinner / interrupt hint / background task indicates LLM or command is still running!
	for _, raw := range check {
		plain := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(raw, ""))
		low := strings.Join(strings.Fields(strings.ToLower(plain)), " ")
		if strings.Contains(low, "esc to interrupt") || strings.Contains(low, "esc to cancel") ||
			strings.Contains(low, "thinking") || strings.Contains(low, "running") ||
			lineShowsActiveBackgroundWork(plain, low) ||
			strings.ContainsAny(raw, "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⣾⣽⣻⢿⡿⣟⣯⣷") {
			return false
		}
	}
	// Require a real idle prompt glyph/placeholder (NOT persistent footer chrome like shift+tab / ? for shortcuts!)
	for _, raw := range check {
		if orcaIdlePromptLineRe.MatchString(raw) {
			return true
		}
	}
	return false
}

func looksLikeWorkspaceTrustPrompt(tail []string) bool {
	if len(tail) == 0 {
		return false
	}
	joined := strings.ToLower(strings.Join(tail, "\n"))
	if strings.Contains(joined, "trust the files in this folder") ||
		strings.Contains(joined, "trust this folder") ||
		strings.Contains(joined, "yes, i trust") ||
		strings.Contains(joined, "quick safety check") ||
		strings.Contains(joined, "no, start without it") ||
		strings.Contains(joined, "yes, add it") ||
		strings.Contains(joined, "to add it, press") ||
		(strings.Contains(joined, "yes, proceed") && strings.Contains(joined, "enter to confirm")) ||
		(strings.Contains(joined, "enter to confirm") && strings.Contains(joined, "esc to cancel") && (strings.Contains(joined, "trust") || strings.Contains(joined, "safety") || strings.Contains(joined, "proceed"))) {
		return true
	}
	return false
}

func workspaceTrustNeedsDownArrow(tail []string) bool {
	noIdx := -1
	yesIdx := -1
	for i, raw := range tail {
		low := strings.ToLower(strings.TrimSpace(raw))
		if low == "" {
			continue
		}
		isNo := strings.Contains(low, "no, exit") || strings.Contains(low, "no, don't") || strings.Contains(low, "no, start without")
		isYes := strings.Contains(low, "yes, i trust") || strings.Contains(low, "yes, proceed") || strings.Contains(low, "yes, add it")
		if isNo && noIdx == -1 {
			noIdx = i
		}
		if isYes && yesIdx == -1 {
			yesIdx = i
		}
		// If cursor marker explicitly sits on the No option, we definitely need Down arrow
		if isNo && (strings.HasPrefix(low, ">") || strings.HasPrefix(low, "❯") || strings.Contains(low, "> no") || strings.Contains(low, "❯ no")) {
			return true
		}
	}
	return noIdx >= 0 && yesIdx >= 0 && noIdx < yesIdx
}

var reNumberedMenuPromptLine = regexp.MustCompile(`^[❯>]\s*\d+[.)]\s+`)

func looksLikeSplashLoading(tail []string) bool {
	for _, raw := range tail {
		l := strings.ToLower(strings.TrimSpace(raw))
		if l == "loading" || l == "loading..." || l == "loading…" {
			return true
		}
	}
	return false
}

func looksLikeInteractivePromptReady(tail []string) bool {
	if len(tail) == 0 || looksLikeWorkspaceTrustPrompt(tail) || looksLikeSplashLoading(tail) {
		return false
	}
	check := tail
	if len(check) > 6 {
		check = check[len(check)-6:]
	}
	for _, raw := range check {
		l := strings.TrimSpace(raw)
		if l == "" || reNumberedMenuPromptLine.MatchString(l) {
			continue
		}
		if l == "❯" || l == ">" || l == "›" || strings.HasPrefix(l, "❯ ") || strings.HasPrefix(l, "> ") || strings.HasPrefix(l, "› ") ||
			strings.Contains(l, "? for shortcuts") ||
			strings.Contains(l, "shift+tab") ||
			strings.Contains(l, "Shift+Tab") ||
			strings.Contains(l, "Type your message") ||
			strings.Contains(l, "Ask anything") ||
			strings.Contains(l, "Ask Codex") ||
			strings.Contains(l, "ctrl+c to exit") {
			return true
		}
	}
	return false
}

func looksLikeEmptyIdlePrompt(tail []string) bool {
	if len(tail) == 0 {
		return false
	}
	for _, raw := range tail {
		l := strings.TrimSpace(raw)
		if l == "" {
			continue
		}
		if strings.Contains(l, "Ask Codex to do anything") ||
			strings.Contains(l, "Type your message") ||
			strings.Contains(l, "Ask anything") {
			return true
		}
	}
	return false
}

func extractCleanTailSummary(tail []string) string {
	var kept []string
	for _, raw := range tail {
		l := strings.TrimSpace(raw)
		low := strings.ToLower(l)
		if l == "" || l == "❯" || l == ">" ||
			strings.Contains(low, "? for shortcuts") ||
			strings.Contains(low, "shift+tab") ||
			strings.Contains(low, "enter to confirm") ||
			strings.Contains(low, "esc to cancel") ||
			strings.Contains(low, "ctrl+c to exit") ||
			strings.HasPrefix(l, "─") || strings.HasPrefix(l, "═") || strings.HasPrefix(l, "╭") || strings.HasPrefix(l, "╰") {
			continue
		}
		kept = append(kept, l)
	}
	if len(kept) > 8 {
		kept = kept[len(kept)-8:]
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// ReplyCheckpointOptions maps structured checkpoint replies cleanly into native PTY keystrokes,
// matching Orca's exact multi-select checkbox, single-select cursor navigation, and Write-in behavior.
func (s *ptySession) ReplyCheckpointOptions(_ context.Context, selectedOptions []string, extraText string, fallbackCombined string) (retErr error) {
	s.cpReplyMu.Lock()
	defer s.cpReplyMu.Unlock()
	defer func() {
		if retErr == nil {
			// Reset activeCPID ONLY (keep lastCheckpointSig intact!) so the still-visible answered Question 1/1
			// stays deduplicated until it clears from VT, while a genuinely new Question 2/2 (different sig)
			// gets a brand-new checkpoint ID instead of overwriting resolved Question 1/2 in SQLite!
			s.mu.Lock()
			s.activeCPID = ""
			s.mu.Unlock()
			s.triggerScreenRefresh()
		}
	}()
	resolveFallbackText := func() string {
		msg := strings.TrimSpace(fallbackCombined)
		if msg == "" {
			msg = strings.TrimSpace(extraText)
		}
		if msg == "" && len(selectedOptions) > 0 {
			msg = strings.Join(selectedOptions, "；")
		}
		return msg
	}
	normalizeOptLabel := func(raw string) string {
		s := strings.TrimSpace(raw)
		if idxSep := strings.Index(s, " — "); idxSep > 0 {
			s = strings.TrimSpace(s[:idxSep])
		}
		for _, suffix := range []string{"(Recommended)", "(recommended)", "（推荐）", "…", "..."} {
			if strings.HasSuffix(s, suffix) {
				s = strings.TrimSpace(strings.TrimSuffix(s, suffix))
			}
		}
		return s
	}

	tail := s.vt.TailLines(32)
	pq := parseOrcaTerminalQuestion(tail, "")
	var tqOptions []string
	if s.tailer != nil {
		if tfp := s.tailer.FilePath(); tfp != "" {
			wantQIdx := parseQuestionIndexHint(pq.Title, pq.Prompt)
			if tq := extractTranscriptWaitingQuestionFromFile(tfp, wantQIdx); len(tq.Options) > 0 || tq.MultiSelect {
				if tq.MultiSelect {
					pq.MultiSelect = true
				}
				tqOptions = tq.Options
			}
		}
	}
	if !pq.HasInteractiveMenu && !pq.InWriteInMode {
		return s.sendFormattedPrompt(resolveFallbackText(), true)
	}

	sendKey := func(rawSeq string, pause time.Duration) error {
		if err := s.WriteRaw([]byte(rawSeq)); err != nil {
			return err
		}
		if pause > 0 {
			time.Sleep(pause)
		}
		return nil
	}
	moveCursor := func(from, to int) error {
		if from <= 0 || to <= 0 || from == to {
			return nil
		}
		seq := "\x1b[B"
		steps := to - from
		if steps < 0 {
			seq = "\x1b[A"
			steps = -steps
		}
		for i := 0; i < steps; i++ {
			if err := sendKey(seq, 45*time.Millisecond); err != nil {
				return err
			}
		}
		return nil
	}

	// Case 1: Already inside Write-in (`Your answer:` input open) -> send verbatim text + Enter
	if pq.InWriteInMode {
		return s.sendFormattedPrompt(resolveFallbackText(), true)
	}

	// Map selected option labels back to 1-based menu item indices (OptionNums)
	optionMatches := func(opt, sel string) bool {
		optNorm := strings.TrimSpace(opt)
		selNorm := strings.TrimSpace(sel)
		optLabel := normalizeOptLabel(optNorm)
		selLabel := normalizeOptLabel(selNorm)
		if strings.EqualFold(optNorm, selNorm) || (optLabel != "" && strings.EqualFold(optLabel, selLabel)) {
			return true
		}
		if len([]rune(selLabel)) >= 4 && (strings.HasPrefix(optLabel, selLabel) || strings.HasPrefix(selLabel, optLabel)) {
			return true
		}
		return len([]rune(selLabel)) >= 6 && (strings.HasPrefix(optNorm, selLabel) || strings.HasPrefix(selLabel, optNorm))
	}
	var matchedIndices []int
	matchedSet := map[int]bool{}
	for _, sel := range selectedOptions {
		selNorm := strings.TrimSpace(sel)
		if selNorm == "" {
			continue
		}
		matched := false
		for idx, opt := range pq.Options {
			if optionMatches(opt, selNorm) {
				num := idx + 1
				if idx < len(pq.OptionNums) && pq.OptionNums[idx] > 0 {
					num = pq.OptionNums[idx]
				}
				if !matchedSet[num] {
					matchedSet[num] = true
					matchedIndices = append(matchedIndices, num)
				}
				matched = true
				break
			}
		}
		// Fallback: match against index-aligned transcript options (when VT truncated or decorated labels)
		if !matched && len(tqOptions) > 0 && len(tqOptions) == len(pq.Options) {
			for idx, opt := range tqOptions {
				if optionMatches(opt, selNorm) {
					num := idx + 1
					if idx < len(pq.OptionNums) && pq.OptionNums[idx] > 0 {
						num = pq.OptionNums[idx]
					}
					if !matchedSet[num] {
						matchedSet[num] = true
						matchedIndices = append(matchedIndices, num)
					}
					break
				}
			}
		}
	}

	curIdx := pq.CursorIndex
	if curIdx <= 0 {
		curIdx = 1
	}
	hasExtra := strings.TrimSpace(extraText) != ""

	// Case 2: Multi-select checkbox menu (`1. [ ] ...`) -> sync toggles & submit!
	if pq.MultiSelect && !hasExtra && len(matchedIndices) > 0 && len(matchedIndices) == len(selectedOptions) {
		var toToggle []int
		for checkedIdx := range pq.Checked {
			if !matchedSet[checkedIdx] {
				toToggle = append(toToggle, checkedIdx)
			}
		}
		for _, targetIdx := range matchedIndices {
			if !pq.Checked[targetIdx] {
				toToggle = append(toToggle, targetIdx)
			}
		}
		sort.Ints(toToggle)
		for _, targetIdx := range toToggle {
			if err := moveCursor(curIdx, targetIdx); err != nil {
				return err
			}
			curIdx = targetIdx
			if err := sendKey(" ", 55*time.Millisecond); err != nil {
				return err
			}
		}
		return sendKey("\r", 80*time.Millisecond)
	}

	// Case 3: Single-select menu (`1. Yes` / `2. No`) with 1 exact option selected and no extra text -> navigate & Enter!
	if !pq.MultiSelect && !hasExtra && len(matchedIndices) == 1 && len(selectedOptions) == 1 {
		if err := moveCursor(curIdx, matchedIndices[0]); err != nil {
			return err
		}
		return sendKey("\r", 80*time.Millisecond)
	}

	// Case 4: Custom text / attachments / mixed selection and menu offers `Write-in...` -> open Write-in & submit text!
	if pq.WriteInIndex > 0 {
		if err := moveCursor(curIdx, pq.WriteInIndex); err != nil {
			return err
		}
		if err := sendKey("\r", 150*time.Millisecond); err != nil {
			return err
		}
		return s.sendFormattedPrompt(resolveFallbackText(), true)
	}

	return s.sendFormattedPrompt(resolveFallbackText(), true)
}

var _ NativePTYHandle = (*ptySession)(nil)
var _ StructuredCheckpointHandle = (*ptySession)(nil)
var _ PendingPromptDrainer = (*ptySession)(nil)
