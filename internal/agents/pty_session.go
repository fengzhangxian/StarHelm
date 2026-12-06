package agents

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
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
		if dirExists(spec.AttachDir) {
			args = append(args, "--add-dir", spec.AttachDir)
		}
		var disallowed []string
		switch mode {
		case domain.PermReadOnly:
			args = append(args, "--permission-mode", "plan")
			disallowed = append(disallowed, DisallowedHighRiskTools...)
		case domain.PermEditable:
			args = append(args, "--permission-mode", "acceptEdits")
			disallowed = append(disallowed, DisallowedHighRiskTools...)
		default:
			args = append(args, "--dangerously-skip-permissions")
		}
		switch spec.IsolationPolicy {
		case domain.IsolationHardDeny:
			if mode != domain.PermAutonomousLocal {
				disallowed = append(disallowed, DisallowedSourceWriteTools...)
			}
		case domain.IsolationFull:
			if spec.EmptyMCPConfig != "" {
				args = append(args, "--mcp-config", spec.EmptyMCPConfig, "--strict-mcp-config")
			}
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
		if m := strings.TrimSpace(spec.Model); m != "" {
			args = append(args, "-m", m)
		}
		if ef := strings.TrimSpace(spec.Effort); ef != "" {
			args = append(args, "-c", fmt.Sprintf(`model_reasoning_effort=%q`, ef))
		}
		if dirExists(spec.AttachDir) {
			args = append(args, "--add-dir", spec.AttachDir)
		}
		switch mode {
		case domain.PermReadOnly:
			args = append(args, "-s", "read-only")
		case domain.PermEditable:
			args = append(args, "-s", "workspace-write")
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
		if dirExists(spec.AttachDir) {
			args = append(args, "--add-dir", spec.AttachDir)
		}
		switch mode {
		case domain.PermReadOnly:
			args = append(args, "--mode", "plan")
		case domain.PermEditable:
			// Default interactive edit confirmation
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
		if dirExists(spec.AttachDir) {
			args = append(args, "--add-dir", spec.AttachDir)
		}
		switch mode {
		case domain.PermReadOnly:
			args = append(args, "--mode", "ask")
		case domain.PermEditable:
			args = append(args, "--auto-review")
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
	lastSentUserText   string
	lastSentUserAt     time.Time
	lastOutputAt       time.Time
	lastTurnStartedAt  time.Time
	turnOutputBytes    int64
	lastCheckpointSig  string
	waitingCheckpoint  bool
	seenMilestones     map[string]bool
	lastScreenSnapshot string
	pendingFollowUps   []string
	tier2LineBuf       strings.Builder
	doneCh             chan struct{}

	evMu       sync.Mutex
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

	proc, err := pty.Start(opts)
	if err != nil {
		return nil, fmt.Errorf("启动 %s 原生终端失败: %w", spec.StationID, err)
	}

	initialPrompt := spec.Prompt
	if resumeID != "" {
		initialPrompt = strings.TrimSpace(spec.ResumePrompt)
	}
	hasInitialPrompt := strings.TrimSpace(initialPrompt) != ""

	s := &ptySession{
		spec:              spec,
		emit:              emit,
		proc:              proc,
		ring:              pty.NewRingBuffer(512 * 1024),
		vt:                pty.NewVTScreen(cols, rows, 600),
		tailer:            tailer,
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

	go s.run(initialPrompt, resumeID != "")
	return s, nil
}

func (s *ptySession) closeCtrlEvents() {
	s.evMu.Lock()
	if !s.evClosed {
		s.evClosed = true
		close(s.ctrlEvCh)
	}
	s.evMu.Unlock()
	<-s.ctrlEvDone
}

func (s *ptySession) emitEvent(ev AgentEvent) {
	if ev.RunID == "" {
		ev.RunID = s.currentRunID()
	}
	if ev.Kind == EventPtyChunk {
		s.emit(ev)
		return
	}
	s.evMu.Lock()
	if s.evClosed {
		s.evMu.Unlock()
		return
	}
	if ev.Kind == EventTermScreen {
		select {
		case s.ctrlEvCh <- ev:
		default:
		}
		s.evMu.Unlock()
		return
	}
	s.ctrlEvCh <- ev
	s.evMu.Unlock()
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
	shouldEmitActive := false
	// For Tier-1 stations (Claude/Codex/Agy), rely on real transcript TurnStarted so empty Enter or local
	// slash commands (/model, /help, /clear) NEVER lock the task in StatusRunning!
	// For Tier-2 stations (Cursor/dsh), track typed characters and only arm EventTurnActive on non-empty, non-slash submits.
	if !SupportsTier1Transcript(s.spec.StationID) {
		for _, b := range data {
			switch b {
			case '\r', '\n':
				line := strings.TrimSpace(s.tier2LineBuf.String())
				s.tier2LineBuf.Reset()
				if line != "" && !strings.HasPrefix(line, "/") && !s.turnActive {
					s.turnActive = true
					s.lastTurnStartedAt = time.Now()
					s.turnOutputBytes = 0
					shouldEmitActive = true
				}
			case 0x03, 0x15: // Ctrl+C / Ctrl+U clears typed line
				s.tier2LineBuf.Reset()
			case 0x7f, 0x08: // Backspace
				cur := s.tier2LineBuf.String()
				if runes := []rune(cur); len(runes) > 0 {
					s.tier2LineBuf.Reset()
					s.tier2LineBuf.WriteString(string(runes[:len(runes)-1]))
				}
			default:
				if b >= 0x20 && s.tier2LineBuf.Len() < 1024 {
					s.tier2LineBuf.WriteByte(b)
				}
			}
		}
	}
	s.mu.Unlock()
	if shouldEmitActive {
		s.emitEvent(AgentEvent{Kind: EventTurnActive})
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err := s.proc.Write(data)
	return err
}

func (s *ptySession) SendTerminalInput(_ context.Context, text string, enter, interrupt, raw bool) error {
	if interrupt {
		return s.WriteRaw([]byte{0x03})
	}
	if raw {
		return s.WriteRaw([]byte(text))
	}
	return s.sendFormattedPrompt(text, enter)
}

func (s *ptySession) SendInput(_ context.Context, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if err := s.sendFormattedPrompt(text, true); err != nil {
		return err
	}
	return nil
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
	if enter && trimmed != "" && !isSlash {
		s.lastSentUserText = trimmed
		s.lastSentUserAt = now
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
	}

	// Use Bracketed Paste (\x1b[200~...\x1b[201~) for multi-line prompts AND non-slash natural-language prompts
	// (leaving short interactive answers like y/n/1 and /commands raw) with a safe ConPTY settle delay before \r.
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	isMultiLine := strings.Contains(normalized, "\n")
	useBracketed := isMultiLine || (!isSlash && len([]rune(trimmed)) >= 6)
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
	s.mu.Unlock()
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
	s.mu.Unlock()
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

func (s *ptySession) run(initialPrompt string, isResume bool) {
	defer close(s.doneCh)
	defer s.closeCtrlEvents()
	defer func() { _ = s.proc.Close() }()

	// 1. Strictly ordered PTY byte reader: single FIFO pending buffer + 16ms frame-paced flush (zero out-of-order chunks!)
	var rawMu sync.Mutex
	var rawPending []byte
	rawNotify := make(chan struct{}, 1)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		buf := make([]byte, 8192)
		for {
			n, err := s.proc.Read(buf)
			if n > 0 {
				rawMu.Lock()
				rawPending = append(rawPending, buf[:n]...)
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
	syncTicker := time.NewTicker(350 * time.Millisecond)
	defer syncTicker.Stop()
	screenTicker := time.NewTicker(3 * time.Second)
	defer screenTicker.Stop()

	flushPending := func() {
		rawMu.Lock()
		if len(rawPending) == 0 {
			rawMu.Unlock()
			return
		}
		batch := rawPending
		rawPending = nil
		rawMu.Unlock()

		seq := s.ring.Write(batch)
		s.vt.Write(batch)
		s.mu.Lock()
		s.lastOutputAt = time.Now()
		s.turnOutputBytes += int64(len(batch))
		s.mu.Unlock()
		if !s.isStopped() {
			s.emitEvent(AgentEvent{Kind: EventPtyChunk, PtyData: batch, PtySeq: seq})
		}
	}

	var lastPollOutputAt time.Time
	var lastIdlePollAt time.Time

	for {
		select {
		case <-rawNotify:
			flushPending()

		case <-frameTicker.C:
			flushPending()

		case <-syncTicker.C:
			flushPending()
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

		case <-screenTicker.C:
			if s.isStopped() {
				continue
			}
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
				if tail := s.vt.TailLines(3); len(tail) > 0 {
					errMsg = truncateLine(strings.Join(tail, " | "), 220)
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

func (s *ptySession) deliverInitialPrompt(prompt string, isResume bool) {
	// Wait until CLI prints its initial prompt/banner and goes quiet for ~450ms (max 7s boot wait).
	bootStart := time.Now()
	maxWait := 7 * time.Second
	if s.spec.StationID == domain.StationClaude || s.spec.StationID == domain.StationAgy {
		maxWait = 9 * time.Second
	}
	sawOutput := false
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
		tail := s.vt.TailLines(8)
		if sawOutput && (looksLikeInteractivePromptReady(tail) && quietFor >= 350*time.Millisecond) {
			break
		}
		if sawOutput && quietFor >= 1400*time.Millisecond && time.Since(bootStart) >= 1500*time.Millisecond {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if s.isStopped() || !s.IsAlive() {
		return
	}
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
			s.emitEvent(AgentEvent{Kind: EventStep, Step: &st})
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
			s.mu.Unlock()
			if wasIdle {
				s.emitEvent(AgentEvent{Kind: EventTurnActive})
			}
		}
		if delta.Interrupted {
			s.mu.Lock()
			wasActive := s.turnActive
			s.turnActive = false
			s.mu.Unlock()
			if wasActive {
				s.emitEvent(AgentEvent{Kind: EventPaused, Phase: "终端已中断，可继续"})
			}
		} else if delta.Failed {
			s.mu.Lock()
			wasActive := s.turnActive
			s.turnActive = false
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
			tailLines := s.vt.TailLines(18)
			dirtyInput := orcaInputBoxDirtyContent(tailLines)
			s.mu.Lock()
			inSteerGrace := !s.steerGraceUntil.IsZero() && time.Now().Before(s.steerGraceUntil)
			sentText := s.lastSentUserText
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
			if inSteerGrace && sentRecently {
				// Turn 1 finished milliseconds after Turn 2 was submitted; keep turnActive for Turn 2.
				s.mu.Unlock()
				return
			}
			wasActive := s.turnActive
			reply := s.lastReply
			if delta.LastReply != "" {
				reply = delta.LastReply
			}
			s.turnActive = false
			s.steerGraceUntil = time.Time{}
			s.steerSubmittedAt = time.Time{}
			s.steerRetriedEnter = false
			hadCP := s.waitingCheckpoint
			s.waitingCheckpoint = false
			s.lastCheckpointSig = ""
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
	tail := s.vt.TailLines(28)
	if len(tail) == 0 {
		return
	}
	s.mu.Lock()
	quietFor := time.Since(s.lastOutputAt)
	turnActive := s.turnActive
	turnAge := time.Since(s.lastTurnStartedAt)
	turnBytes := s.turnOutputBytes
	lastReply := s.lastReply
	s.mu.Unlock()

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

	// Interactive approval / question detection across ALL 5 CLI stations
	if turnActive && quietFor >= 1500*time.Millisecond {
		pq := parseOrcaTerminalQuestion(tail, lastReply)
		if pq.HasInteractiveMenu && len(pq.Options) >= 2 {
			sig := pq.Title + "|" + strings.Join(pq.Options, "|")
			s.mu.Lock()
			alreadySent := s.waitingCheckpoint && s.lastCheckpointSig == sig
			if !alreadySent {
				s.waitingCheckpoint = true
				s.lastCheckpointSig = sig
			}
			s.mu.Unlock()
			if !alreadySent {
				title := pq.Title
				if title == "" {
					title = "终端等待你的确认"
				}
				kind := "question"
				if pq.IsApproval {
					kind = "permission"
				}
				s.emitEvent(AgentEvent{
					Kind: EventCheckpoint,
					Checkpoint: &domain.Checkpoint{
						ID:        "cp_" + uuid.NewString()[:8],
						TaskID:    s.spec.TaskID,
						RunID:     runID,
						Kind:      kind,
						Title:     title,
						Prompt:    pq.Prompt,
						Command:   pq.Command,
						Options:   pq.Options,
						CreatedAt: time.Now().UTC(),
					},
				})
			}
		}
	} else {
		s.mu.Lock()
		hadCP := s.waitingCheckpoint
		if hadCP && quietFor < 500*time.Millisecond {
			s.waitingCheckpoint = false
			s.lastCheckpointSig = ""
		} else {
			hadCP = false
		}
		s.mu.Unlock()
		if hadCP {
			s.emitEvent(AgentEvent{Kind: EventCheckpointCleared})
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
		if turnActive && !s.waitingCheckpoint && turnBytes >= 64 && turnAge >= 5*time.Second && quietFor >= 4500*time.Millisecond && looksLikeTier2IdlePrompt(tail) {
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

func (s *ptySession) isDuplicateRecentUserStep(title string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastSentUserText == "" || time.Since(s.lastSentUserAt) > 15*time.Second {
		return false
	}
	a := strings.TrimSpace(title)
	b := strings.TrimSpace(s.lastSentUserText)
	if a == b || strings.HasPrefix(b, a) || strings.HasPrefix(a, b) {
		s.lastSentUserText = ""
		return true
	}
	return false
}

func (s *ptySession) persistScreenSnapshot(force bool) {
	plain := s.vt.PlainText(500)
	if plain == "" {
		return
	}
	s.mu.Lock()
	unchanged := !force && plain == s.lastScreenSnapshot
	if !unchanged {
		s.lastScreenSnapshot = plain
	}
	s.mu.Unlock()
	if unchanged {
		return
	}
	s.emitEvent(AgentEvent{
		Kind:          EventTermScreen,
		Screen:        plain,
		ReplaceScreen: true,
	})
}

func looksLikeTier2IdlePrompt(tail []string) bool {
	if len(tail) == 0 {
		return false
	}
	check := tail
	if len(check) > 6 {
		check = check[len(check)-6:]
	}
	// Reject if active spinner / interrupt hint indicates LLM or command is still running!
	for _, raw := range check {
		low := strings.ToLower(strings.TrimSpace(raw))
		if strings.Contains(low, "esc to interrupt") || strings.Contains(low, "esc to cancel") ||
			strings.Contains(low, "thinking") || strings.Contains(low, "running") ||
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

func looksLikeInteractivePromptReady(tail []string) bool {
	if len(tail) == 0 {
		return false
	}
	check := tail
	if len(check) > 6 {
		check = check[len(check)-6:]
	}
	for _, raw := range check {
		l := strings.TrimSpace(raw)
		if l == "" {
			continue
		}
		if l == "❯" || l == ">" || strings.HasPrefix(l, "❯ ") || strings.HasPrefix(l, "> ") ||
			strings.Contains(l, "? for shortcuts") ||
			strings.Contains(l, "shift+tab") ||
			strings.Contains(l, "Shift+Tab") ||
			strings.Contains(l, "Type your message") ||
			strings.Contains(l, "Ask anything") ||
			strings.Contains(l, "ctrl+c to exit") {
			return true
		}
	}
	return false
}

func extractCleanTailSummary(tail []string) string {
	var kept []string
	for _, raw := range tail {
		l := strings.TrimSpace(raw)
		if l == "" || l == "❯" || l == ">" ||
			strings.Contains(l, "? for shortcuts") ||
			strings.Contains(l, "shift+tab") ||
			strings.Contains(l, "Shift+Tab") ||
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

// ReplyCheckpointOptions maps structured checkpoint replies cleanly into native PTY keystrokes.
func (s *ptySession) ReplyCheckpointOptions(_ context.Context, selectedOptions []string, extraText string, fallbackCombined string) error {
	tail := s.vt.TailLines(28)
	pq := parseOrcaTerminalQuestion(tail, "")
	if pq.HasInteractiveMenu && len(pq.Options) > 0 && len(selectedOptions) > 0 {
		want := strings.TrimSpace(selectedOptions[0])
		for idx, opt := range pq.Options {
			if strings.EqualFold(strings.TrimSpace(opt), want) {
				if idx < len(pq.OptionNums) && pq.OptionNums[idx] > 0 {
					return s.sendFormattedPrompt(fmt.Sprintf("%d", pq.OptionNums[idx]), true)
				}
				var seq strings.Builder
				for i := 0; i < idx; i++ {
					seq.WriteString("\x1b[B")
				}
				seq.WriteString("\r")
				return s.WriteRaw([]byte(seq.String()))
			}
		}
	}
	msg := strings.TrimSpace(fallbackCombined)
	if msg == "" {
		msg = strings.TrimSpace(extraText)
	}
	if msg == "" && len(selectedOptions) > 0 {
		msg = strings.Join(selectedOptions, "；")
	}
	return s.sendFormattedPrompt(msg, true)
}

var _ NativePTYHandle = (*ptySession)(nil)
var _ StructuredCheckpointHandle = (*ptySession)(nil)
var _ PendingPromptDrainer = (*ptySession)(nil)
