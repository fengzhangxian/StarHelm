package agents

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"starhelm/internal/domain"
)

// Registry holds runners for all 4 agent stations.
type Registry struct {
	runners map[domain.StationID]Runner
}

func NewRegistry() *Registry {
	return &Registry{
		runners: map[domain.StationID]Runner{
			domain.StationClaude: &ClaudeRunner{},
			domain.StationAgy:    &AgyRunner{},
			domain.StationOrca:   &OrcaRunner{},
			domain.StationT3Code: &T3CodeRunner{},
		},
	}
}

func (r *Registry) Register(runner Runner) {
	r.runners[runner.StationID()] = runner
}

func (r *Registry) Get(id domain.StationID) (Runner, bool) {
	rn, ok := r.runners[id]
	return rn, ok
}

// streamSession manages a streaming CLI child process (Claude Code / Antigravity) with follow-up turn support via --resume.
type streamSession struct {
	spec        RunSpec
	buildArgs   func(spec RunSpec, resumeID string) []string
	formatStdin func(prompt string) string // nil = plain text stdin (Claude); JSON user event for Antigravity official stream-json
	emit        func(AgentEvent)
	detachable  bool

	turnMu              sync.Mutex // serializes follow-up turns so two processes never race on the same session
	mu                  sync.Mutex
	cmd                 *exec.Cmd
	cancelTurn          context.CancelFunc
	sessionID           string
	running             bool
	completed           bool
	aborted             bool
	detached            bool
	pausedForCheckpoint bool
	pendingPrompts      []string
	lastBlockedMatch    string
	approvedOnce        map[string]bool
	resultErr           string
	summary             strings.Builder
}

func (s *streamSession) SessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID
}

func (s *streamSession) Detachable() bool { return s.detachable }

func (s *streamSession) Abort() error {
	s.mu.Lock()
	s.aborted = true
	s.pendingPrompts = nil
	cmd := s.cmd
	cancel := s.cancelTurn
	s.mu.Unlock()
	// Kill entire process tree BEFORE cancel() so cmd.exe -> node.exe grandchildren on Windows are terminated atomically.
	if cmd != nil && cmd.Process != nil {
		_ = killProcessTree(cmd.Process.Pid)
	}
	if cancel != nil {
		cancel()
	}
	return nil
}

func (s *streamSession) Detach() error {
	s.mu.Lock()
	s.detached = true
	s.pendingPrompts = nil
	s.mu.Unlock()
	return nil
}

func (s *streamSession) SendInput(ctx context.Context, text string) error {
	s.mu.Lock()
	if s.aborted || s.detached || s.completed {
		s.mu.Unlock()
		return errors.New("当前会话已结束或已分离，无法继续发送指令")
	}
	sid := s.sessionID
	if sid == "" {
		s.mu.Unlock()
		return errors.New("当前会话尚未分配可续接的 sessionId，请稍候重试")
	}
	// If user explicitly approved the last intercepted high-risk action, grant one-time bypass so resume doesn't loop.
	if strings.Contains(text, "放行该动作") && s.lastBlockedMatch != "" {
		if s.approvedOnce == nil {
			s.approvedOnce = map[string]bool{}
		}
		s.approvedOnce[strings.ToLower(s.lastBlockedMatch)] = true
		s.lastBlockedMatch = ""
	}
	if s.running {
		s.pendingPrompts = append(s.pendingPrompts, text)
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	go s.runTurn(context.Background(), text, sid)
	return nil
}

// readLinesBounded drains r completely until io.EOF without ever aborting on lines exceeding maxBytes
// (preventing Windows child-process pipe buffer deadlocks when tools emit huge JSON/diff lines).
func readLinesBounded(r io.Reader, maxBytes int, onLine func(string)) {
	br := bufio.NewReaderSize(r, 64*1024)
	var lineBuf strings.Builder
	truncated := false
	for {
		frag, isPrefix, err := br.ReadLine()
		if len(frag) > 0 && !truncated {
			if lineBuf.Len()+len(frag) > maxBytes {
				rem := maxBytes - lineBuf.Len()
				if rem > 0 {
					lineBuf.Write(frag[:rem])
				}
				truncated = true
			} else {
				lineBuf.Write(frag)
			}
		}
		if !isPrefix {
			if lineBuf.Len() > 0 {
				if onLine != nil {
					onLine(lineBuf.String())
				}
				lineBuf.Reset()
			}
			truncated = false
		}
		if err != nil {
			if lineBuf.Len() > 0 && onLine != nil {
				onLine(lineBuf.String())
			}
			return
		}
	}
}

func (s *streamSession) runTurn(ctx context.Context, prompt, resumeID string) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()

	curPrompt := prompt
	curResume := resumeID

	for {
		turnCtx, turnCancel := context.WithCancel(ctx)

		s.mu.Lock()
		if s.aborted || s.detached {
			s.running = false
			s.mu.Unlock()
			turnCancel()
			return
		}
		s.running = true
		s.pausedForCheckpoint = false
		s.cancelTurn = turnCancel
		s.resultErr = ""
		s.summary.Reset()
		spec := s.spec
		s.mu.Unlock()

		args := s.buildArgs(spec, curResume)
		cmd := exec.CommandContext(turnCtx, spec.ExecutablePath, args...)
		if spec.WorkDir != "" {
			cmd.Dir = spec.WorkDir
		}
		// Pass multi-line prompt over stdin (official NDJSON user event for Antigravity, plain text for Claude)
		// so Windows .cmd wrappers never mangle &, |, %, ^ or exceed 32KB argv limits!
		stdinPayload := curPrompt
		if s.formatStdin != nil {
			stdinPayload = s.formatStdin(curPrompt)
		}
		cmd.Stdin = strings.NewReader(stdinPayload)
		configureCmdWindow(cmd)

		stdout, err := cmd.StdoutPipe()
		if err != nil {
			turnCancel()
			s.mu.Lock()
			s.running = false
			s.completed = true
			s.cancelTurn = nil
			s.mu.Unlock()
			s.emit(AgentEvent{Kind: EventFailed, Error: fmt.Sprintf("stdout pipe: %v", err)})
			return
		}
		stderr, err := cmd.StderrPipe()
		if err != nil {
			turnCancel()
			s.mu.Lock()
			s.running = false
			s.completed = true
			s.cancelTurn = nil
			s.mu.Unlock()
			s.emit(AgentEvent{Kind: EventFailed, Error: fmt.Sprintf("stderr pipe: %v", err)})
			return
		}

		if err := cmd.Start(); err != nil {
			turnCancel()
			s.mu.Lock()
			s.running = false
			s.completed = true
			s.cancelTurn = nil
			s.mu.Unlock()
			s.emit(AgentEvent{Kind: EventFailed, Error: fmt.Sprintf("启动 %s 失败: %v", s.spec.StationID, err)})
			return
		}
		s.mu.Lock()
		if s.aborted {
			s.running = false
			s.cancelTurn = nil
			s.mu.Unlock()
			if cmd.Process != nil {
				_ = killProcessTree(cmd.Process.Pid)
			}
			turnCancel()
			_ = cmd.Wait()
			return
		}
		s.cmd = cmd
		s.mu.Unlock()

		var stderrBuf strings.Builder
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			readLinesBounded(stderr, 256*1024, func(line string) {
				ln := strings.TrimSpace(line)
				if ln != "" && stderrBuf.Len() < 4096 {
					stderrBuf.WriteString(ln + "\n")
				}
			})
		}()

		s.consumeStream(stdout)
		wg.Wait()
		waitErr := cmd.Wait()
		turnCancel()

		s.mu.Lock()
		aborted := s.aborted
		detached := s.detached
		pausedCP := s.pausedForCheckpoint
		resErr := strings.TrimSpace(s.resultErr)
		summary := strings.TrimSpace(s.summary.String())
		s.cmd = nil
		s.cancelTurn = nil
		// If user sent steer prompts while this turn was running, drain them inside the same active run BEFORE emitting EventCompleted!
		if !aborted && !detached && !pausedCP && waitErr == nil && resErr == "" && len(s.pendingPrompts) > 0 && s.sessionID != "" {
			curPrompt = strings.Join(s.pendingPrompts, "\n\n")
			s.pendingPrompts = nil
			curResume = s.sessionID
			s.mu.Unlock()
			continue
		}
		s.running = false
		if !aborted && !detached && !pausedCP {
			s.completed = true
		}
		s.mu.Unlock()

		if aborted || detached || pausedCP {
			return
		}
		if waitErr != nil || resErr != "" {
			msg := resErr
			if msg == "" {
				msg = strings.TrimSpace(stderrBuf.String())
			}
			if msg == "" && waitErr != nil {
				msg = waitErr.Error()
			}
			s.emit(AgentEvent{Kind: EventFailed, Error: msg})
			return
		}
		if summary == "" {
			summary = "智能体已完成本轮执行，请核对改动与验证结果。"
		}
		s.emit(AgentEvent{
			Kind:         EventCompleted,
			Summary:      summary,
			VerifyResult: "请核对上方步骤流中的本地构建与单测结果",
		})
		return
	}
}

func (s *streamSession) consumeStream(r io.Reader) {
	readLinesBounded(r, 2*1024*1024, func(line string) {
		line = strings.TrimSpace(line)
		if line == "" {
			return
		}
		s.parseStreamLine(line)
	})
}

func (s *streamSession) parseStreamLine(line string) {
	s.mu.Lock()
	stop := s.aborted || s.detached
	s.mu.Unlock()
	if stop {
		return
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(line), &obj); err != nil {
		// Fallback plain text output
		s.emitStep("OUT", truncateLine(line, 260), "", line)
		return
	}

	// Capture resumable session_id / conversation_id (top-level or nested inside Antigravity step_update/result envelopes)
	captureSID := func(m map[string]any) {
		if m == nil {
			return
		}
		for _, k := range []string{"session_id", "sessionId", "conversation_id", "conversationId"} {
			if sid, ok := m[k].(string); ok && sid != "" {
				s.mu.Lock()
				changed := s.sessionID != sid
				s.sessionID = sid
				s.mu.Unlock()
				if changed {
					s.emit(AgentEvent{Kind: EventSessionID, SessionID: sid})
				}
			}
		}
	}
	captureSID(obj)

	// Official Antigravity CLI NDJSON stream-json protocol (`event`: "init" | "step_update" | "result")
	if agyEv, ok := obj["event"].(string); ok && agyEv != "" {
		switch agyEv {
		case "init":
			if initObj, _ := obj["init"].(map[string]any); initObj != nil {
				pm, _ := initObj["permission_mode"].(string)
				s.emitStep("TOOL", fmt.Sprintf("Antigravity 会话已初始化（权限模式=%s）", pm), "", line)
			}
		case "step_update":
			su, _ := obj["step_update"].(map[string]any)
			if su == nil {
				return
			}
			captureSID(su)
			stepType, _ := su["step_type"].(string)
			state, _ := su["state"].(string)
			switch stepType {
			case "agent_response":
				if delta, _ := su["text_delta"].(string); delta != "" {
					s.mu.Lock()
					s.summary.WriteString(delta)
					s.mu.Unlock()
					if state == "DONE" {
						s.emitStep("OUT", truncateLine(strings.TrimSpace(s.summary.String()), 320), "", line)
					}
				}
			case "tool":
				tName, _ := su["tool_name"].(string)
				toolInfo, _ := su["tool_info"].(map[string]any)
				if tName == "" && toolInfo != nil {
					tName, _ = toolInfo["name"].(string)
				}
				var params any
				if toolInfo != nil {
					params = toolInfo["parameters"]
				}
				inp, _ := json.Marshal(params)
				fullCmd := fmt.Sprintf("%s %s", tName, string(inp))
				title := fmt.Sprintf("%s %s", tName, truncateLine(string(inp), 160))
				kind := "TOOL"
				if strings.Contains(strings.ToLower(tName), "command") || strings.EqualFold(tName, "bash") {
					kind = "CMD"
				}
				if hit, matched := DetectHighRiskAction(fullCmd); hit {
					s.interceptHighRisk(matched, title)
				}
				if state == "DONE" || state == "" {
					s.emitStep(kind, title, "", line)
				}
			case "checkpoint":
				if state == "DONE" {
					s.emitStep("THINK", "Antigravity 已记录执行检查点", "", line)
				}
			}
		case "result":
			resObj, _ := obj["result"].(map[string]any)
			if resObj == nil {
				return
			}
			captureSID(resObj)
			status, _ := resObj["status"].(string)
			errMsg, _ := resObj["error"].(string)
			respTxt, _ := resObj["response"].(string)
			if strings.TrimSpace(respTxt) != "" {
				s.mu.Lock()
				s.summary.Reset()
				s.summary.WriteString(respTxt)
				s.mu.Unlock()
				s.emitStep("OUT", truncateLine(respTxt, 320), "", line)
			}
			if status != "" && !strings.EqualFold(status, "SUCCESS") {
				if strings.TrimSpace(errMsg) == "" {
					errMsg = "Antigravity 返回异常状态：" + status
				}
				s.mu.Lock()
				s.resultErr = errMsg
				s.mu.Unlock()
				s.emitStep("SYSTEM", "错误: "+errMsg, "", line)
			}
		}
		return
	}

	typ, _ := obj["type"].(string)
	switch typ {
	case "assistant", "message":
		if msg, ok := obj["message"].(map[string]any); ok {
			if blocks, ok := msg["content"].([]any); ok {
				for _, blk := range blocks {
					bm, ok := blk.(map[string]any)
					if !ok {
						continue
					}
					bt, _ := bm["type"].(string)
					switch bt {
					case "thinking":
						if txt, _ := bm["thinking"].(string); txt != "" {
							s.emitStep("THINK", truncateLine(txt, 260), "", line)
						}
					case "tool_use":
						name, _ := bm["name"].(string)
						inp, _ := json.Marshal(bm["input"])
						fullCmd := fmt.Sprintf("%s %s", name, string(inp))
						title := fmt.Sprintf("%s %s", name, truncateLine(string(inp), 160))
						kind := "TOOL"
						if strings.EqualFold(name, "bash") || strings.Contains(strings.ToLower(name), "command") {
							kind = "CMD"
						}
						if hit, matched := DetectHighRiskAction(fullCmd); hit {
							s.interceptHighRisk(matched, title)
						}
						s.emitStep(kind, title, "", line)
					case "text":
						if txt, _ := bm["text"].(string); strings.TrimSpace(txt) != "" {
							s.mu.Lock()
							s.summary.Reset()
							s.summary.WriteString(txt)
							s.mu.Unlock()
							s.emitStep("OUT", truncateLine(txt, 320), "", line)
						}
					}
				}
			}
		}
	case "result":
		if resTxt, ok := obj["result"].(string); ok && strings.TrimSpace(resTxt) != "" {
			s.mu.Lock()
			s.summary.Reset()
			s.summary.WriteString(resTxt)
			s.mu.Unlock()
			s.emitStep("OUT", truncateLine(resTxt, 320), "", line)
		}
	case "error":
		if errTxt, ok := obj["error"].(string); ok && errTxt != "" {
			s.mu.Lock()
			s.resultErr = errTxt
			s.mu.Unlock()
			s.emitStep("SYSTEM", "错误: "+errTxt, "", line)
		}
	}
}

func (s *streamSession) UpdateRunConfig(model, effort string, mode domain.PermissionMode, sandbox, agySettings string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.spec.Model = strings.TrimSpace(model)
	s.spec.Effort = strings.TrimSpace(effort)
	if mode != "" {
		s.spec.PermissionMode = mode
	}
	s.spec.Sandbox = strings.TrimSpace(sandbox)
	s.spec.AgySettingsConfig = agySettings
}

func (s *streamSession) interceptHighRisk(matched, title string) {
	matchKey := strings.ToLower(matched)
	s.mu.Lock()
	mode := s.spec.PermissionMode
	approved := s.approvedOnce[matchKey]
	if approved {
		delete(s.approvedOnce, matchKey)
	}
	s.mu.Unlock()
	// Freedom-first: in autonomous_local mode do not kill/block the turn mid-stream.
	if approved || mode == domain.PermAutonomousLocal {
		return
	}
	// Halt current turn immediately so execution pauses for user confirmation and EventCompleted cannot overwrite StatusNeedsMe! (§4.5 / D3)
	s.mu.Lock()
	s.pausedForCheckpoint = true
	s.lastBlockedMatch = matched
	curCmd := s.cmd
	s.mu.Unlock()
	if curCmd != nil && curCmd.Process != nil {
		_ = killProcessTree(curCmd.Process.Pid)
	}
	s.emit(AgentEvent{
		Kind: EventCheckpoint,
		Checkpoint: &domain.Checkpoint{
			ID:        "cp_" + uuid.NewString()[:8],
			TaskID:    s.spec.TaskID,
			RunID:     s.spec.RunID,
			Kind:      "high_risk",
			Title:     "高危外部动作拦截",
			Prompt:    fmt.Sprintf("检测到高危动作 `%s`，已拦截暂停等待人工确认。", matched),
			Command:   title,
			Options:   []string{"放行该动作", "拒绝并继续本地修改"},
			HighRisk:  true,
			CreatedAt: time.Now().UTC(),
		},
	})
}

func (s *streamSession) emitStep(kind, title, diff, raw string) {
	s.mu.Lock()
	stop := s.aborted || s.detached
	s.mu.Unlock()
	if stop {
		return
	}
	if len(raw) > 8192 {
		raw = truncateLine(raw, 4096)
	}
	s.emit(AgentEvent{
		Kind: EventStep,
		Step: &domain.StepEvent{
			TaskID:    s.spec.TaskID,
			RunID:     s.spec.RunID,
			Timestamp: time.Now().Local().Format("15:04:05"),
			Kind:      kind,
			Title:     title,
			Diff:      diff,
			Raw:       raw,
			CreatedAt: time.Now().UTC(),
		},
	})
}

// =========================================================================
// 1. Claude Code Runner
// =========================================================================
type ClaudeRunner struct{}

func (c *ClaudeRunner) StationID() domain.StationID { return domain.StationClaude }

func (c *ClaudeRunner) Start(ctx context.Context, spec RunSpec, emit func(AgentEvent)) (SessionHandle, error) {
	if spec.ExecutablePath == "" {
		return nil, errors.New("Claude Code 未就绪")
	}
	sess := &streamSession{
		spec:       spec,
		emit:       emit,
		detachable: true,
		sessionID:  spec.ResumeSessionID,
		buildArgs:  buildClaudeArgs,
	}
	prompt := spec.Prompt
	if spec.ResumeSessionID != "" && strings.TrimSpace(spec.ResumePrompt) != "" {
		prompt = spec.ResumePrompt
	}
	go sess.runTurn(context.Background(), prompt, spec.ResumeSessionID)
	return sess, nil
}

func dirHasFiles(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	entries, err := os.ReadDir(dir)
	return err == nil && len(entries) > 0
}

func buildClaudeArgs(spec RunSpec, resumeID string) []string {
	// Keep CLI args minimal; prompt is fed purely through stdin (never as an argv flag).
	args := []string{"-p", "--output-format", "stream-json", "--verbose"}
	if resumeID != "" {
		args = append(args, "--resume", resumeID)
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
	mode := spec.PermissionMode
	if mode == "" {
		mode = domain.PermAutonomousLocal
	}
	var disallowed []string
	switch mode {
	case domain.PermReadOnly:
		args = append(args, "--permission-mode", "plan")
		disallowed = append(disallowed, DisallowedHighRiskTools...)
	case domain.PermEditable:
		args = append(args, "--permission-mode", "acceptEdits")
		disallowed = append(disallowed, DisallowedHighRiskTools...)
	default: // PermAutonomousLocal — freedom-first default: zero extra tool bans!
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
	return args
}

// =========================================================================
// 2. Antigravity CLI (agy) Runner (Official Headless stream-json Protocol)
// =========================================================================
type AgyRunner struct{}

func (a *AgyRunner) StationID() domain.StationID { return domain.StationAgy }

// FormatAgyStreamInput wraps a prompt into the official Antigravity CLI NDJSON user event
// (`--input-format stream-json --output-format stream-json`, per https://antigravity.google/docs/cli/headless).
func FormatAgyStreamInput(prompt string) string {
	b, _ := json.Marshal(map[string]any{
		"event":   "user",
		"message": map[string]any{"content": prompt},
	})
	return string(b) + "\n"
}

func (a *AgyRunner) Start(ctx context.Context, spec RunSpec, emit func(AgentEvent)) (SessionHandle, error) {
	if spec.ExecutablePath == "" {
		return nil, errors.New("Antigravity CLI 未就绪")
	}
	sess := &streamSession{
		spec:        spec,
		emit:        emit,
		detachable:  true,
		sessionID:   spec.ResumeSessionID,
		buildArgs:   buildAgyArgs,
		formatStdin: FormatAgyStreamInput,
	}
	prompt := spec.Prompt
	if spec.ResumeSessionID != "" && strings.TrimSpace(spec.ResumePrompt) != "" {
		prompt = spec.ResumePrompt
	}
	go sess.runTurn(context.Background(), prompt, spec.ResumeSessionID)
	return sess, nil
}

func buildAgyArgs(spec RunSpec, resumeID string) []string {
	// Minimal Antigravity CLI headless stdin protocol: prompt is delivered via stdin JSON user event,
	// keeping CLI flags down to the bare minimum (`--input-format stream-json --output-format stream-json --dangerously-skip-permissions`).
	mode := spec.PermissionMode
	if mode == "" {
		mode = domain.PermAutonomousLocal
	}
	args := []string{"--input-format", "stream-json", "--output-format", "stream-json"}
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
	sandbox := strings.ToLower(strings.TrimSpace(spec.Sandbox))
	switch mode {
	case domain.PermReadOnly:
		args = append(args, "--mode", "plan")
		if sandbox != "off" {
			args = append(args, "--sandbox")
		}
	case domain.PermEditable:
		args = append(args, "--mode", "auto")
		if sandbox != "off" {
			args = append(args, "--sandbox")
		}
	default: // PermAutonomousLocal — minimal freedom-first default
		args = append(args, "--dangerously-skip-permissions")
		if sandbox == "on" {
			args = append(args, "--sandbox")
		}
	}
	if spec.AgySettingsConfig != "" {
		args = append(args, "--settings", spec.AgySettingsConfig)
	}
	if strings.TrimSpace(spec.CustomArgs) != "" {
		args = append(args, splitCustomArgs(spec.CustomArgs)...)
	}
	return args
}

// limitedBuffer caps captured CLI output to prevent unbounded memory growth on noisy streams
// while still draining all bytes (returning len(p), nil) so child pipes never stall.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if rem := l.max - l.buf.Len(); rem > 0 {
		if len(p) > rem {
			_, _ = l.buf.Write(p[:rem])
		} else {
			_, _ = l.buf.Write(p)
		}
	}
	return len(p), nil
}

func (l *limitedBuffer) Bytes() []byte { return l.buf.Bytes() }

// configureCmdLifecycle attaches hidden-window flags, Windows process-tree cancellation, and bounded WaitDelay
// so timed-out .cmd wrappers (like t3.cmd -> node.exe) never leave orphan grandchildren holding pipes open.
func configureCmdLifecycle(cmd *exec.Cmd) {
	configureCmdWindow(cmd)
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return killProcessTree(cmd.Process.Pid)
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
}

// runCmdSplitOutput executes a CLI command with stdout and stderr strictly separated and memory-bounded
// so Node/CLI warnings on stderr never corrupt JSON parsing on stdout, and guarantees process-tree cleanup on timeout.
func runCmdSplitOutput(ctx context.Context, dir, stdinText, exe string, args ...string) (stdoutBytes, stderrBytes []byte, err error) {
	cmd := exec.CommandContext(ctx, exe, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if stdinText != "" {
		cmd.Stdin = strings.NewReader(stdinText)
	}
	outBuf := &limitedBuffer{max: 2 * 1024 * 1024}
	errBuf := &limitedBuffer{max: 256 * 1024}
	cmd.Stdout = outBuf
	cmd.Stderr = errBuf
	configureCmdLifecycle(cmd)
	err = cmd.Run()
	return outBuf.Bytes(), errBuf.Bytes(), err
}

func formatCmdErrDetail(stdout, stderr []byte) string {
	if s := strings.TrimSpace(string(stderr)); s != "" {
		return s
	}
	return strings.TrimSpace(string(stdout))
}

// =========================================================================
// 3. Orca Runner (Managed Worktree + Terminal / Desktop-Visible Session)
// =========================================================================
type OrcaRunner struct{}

func (o *OrcaRunner) StationID() domain.StationID { return domain.StationOrca }

func (o *OrcaRunner) Start(ctx context.Context, spec RunSpec, emit func(AgentEvent)) (SessionHandle, error) {
	if spec.ExecutablePath == "" {
		return nil, errors.New("Orca CLI 未就绪")
	}
	sCtx, sCancel := context.WithCancel(context.Background())
	s := &orcaSession{
		spec:      spec,
		emit:      emit,
		sessionID: spec.ResumeSessionID,
		ctx:       sCtx,
		cancel:    sCancel,
	}
	go s.run()
	return s, nil
}

type orcaSession struct {
	spec             RunSpec
	emit             func(AgentEvent)
	ctx              context.Context
	cancel           context.CancelFunc
	mu               sync.Mutex
	sessionID        string
	aborted          bool
	detached         bool
	cmd              *exec.Cmd
	steerPending     bool
	steerGraceUntil  time.Time
	lastObsUpdatedAt int64
	lastObsMsg       string
}

func (o *orcaSession) SessionID() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.sessionID
}
func (o *orcaSession) Detachable() bool { return true }
func (o *orcaSession) Detach() error {
	o.mu.Lock()
	o.detached = true
	cancel := o.cancel
	o.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}
func (o *orcaSession) Abort() error {
	o.mu.Lock()
	o.aborted = true
	sid := o.sessionID
	exePath := o.spec.ExecutablePath
	cancel := o.cancel
	o.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	// Send Ctrl+C to interrupt the running turn cleanly without destroying the Orca Desktop tab/history.
	if sid != "" && !strings.HasPrefix(sid, "orca_session_id:") {
		cCtx, cCancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
		_, _, _ = runCmdSplitOutput(cCtx, "", "", exePath, "terminal", "send", "--terminal", sid, "--text", "\x03")
		cCancel()
	}
	return nil
}
func (o *orcaSession) UpdateRunConfig(model, effort string, mode domain.PermissionMode, sandbox, agySettings string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.spec.Model = strings.TrimSpace(model)
	o.spec.Effort = strings.TrimSpace(effort)
	if mode != "" {
		o.spec.PermissionMode = mode
	}
	o.spec.Sandbox = strings.TrimSpace(sandbox)
}

func (o *orcaSession) SendInput(ctx context.Context, text string) error {
	o.mu.Lock()
	if o.aborted || o.detached {
		o.mu.Unlock()
		return errors.New("Orca 会话已停止或已分离")
	}
	sid := o.sessionID
	attachDir := o.spec.AttachDir
	exePath := o.spec.ExecutablePath
	o.mu.Unlock()

	if sid == "" {
		return errors.New("Orca 终端尚未就绪")
	}
	if strings.HasPrefix(sid, "orca_session_id:") {
		return errors.New("该 Orca 会话为 Chat 标签页，请点击「在 Orca 桌面端查看会话」直接在 Orca 中继续输入")
	}
	payload := strings.TrimSpace(text)
	if payload == "" {
		return nil
	}
	// `orca terminal send --enter` uses official bracketed-paste for recognized TUI agents,
	// so multi-line prompts up to 2400 runes can be pasted verbatim like real human input!
	if len([]rune(payload)) > 2400 {
		if attachDir != "" {
			_ = os.MkdirAll(attachDir, 0o755)
			fPath := filepath.Join(attachDir, fmt.Sprintf("steer-%d.md", time.Now().UnixNano()))
			if err := os.WriteFile(fPath, []byte(payload), 0o600); err == nil {
				payload = "请阅读并执行：" + fPath
			} else {
				payload = truncateLine(payload, 2400)
			}
		} else {
			payload = truncateLine(payload, 2400)
		}
	}
	out, errOut, err := runCmdSplitOutput(ctx, "", "", exePath, "terminal", "send", "--terminal", sid, "--text", payload, "--enter", "--wait-submit", "6", "--json")
	if err != nil {
		return fmt.Errorf("发送到 Orca 终端失败: %s (%v)", truncateLine(formatCmdErrDetail(out, errOut), 180), err)
	}
	// Only arm steerPending + grace window AFTER send succeeds so failed sends never poison watcher state.
	o.mu.Lock()
	o.steerPending = true
	o.steerGraceUntil = time.Now().Add(18 * time.Second)
	o.mu.Unlock()
	return nil
}

type orcaLaunchTarget struct {
	WorktreeSelector string // e.g. "id:<wtId>" or "path:<dir>"
	GitRepoID        string // when non-empty, use `orca worktree create --repo id:<GitRepoID>`
	DisplayWorkspace string
}

func normWinPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return strings.ToLower(filepath.Clean(p))
}

func isPathInside(child, parent string) bool {
	c := normWinPath(child)
	p := normWinPath(parent)
	if c == "" || p == "" {
		return false
	}
	if c == p {
		return true
	}
	sep := string(filepath.Separator)
	if !strings.HasSuffix(p, sep) {
		p += sep
	}
	return strings.HasPrefix(c, p)
}

// resolveOrcaDesktopTarget ensures Orca launches into a workspace visibly active in Orca Desktop's sidebar
// (supporting BOTH git worktrees AND folder-workspaces via `orca worktree ps --json`).
func resolveOrcaDesktopTarget(ctx context.Context, exePath string, spec RunSpec) orcaLaunchTarget {
	candidates := []string{}
	if rp := strings.TrimSpace(spec.RepoPath); rp != "" {
		candidates = append(candidates, rp)
	}
	if wd := strings.TrimSpace(spec.WorkDir); wd != "" {
		candidates = append(candidates, wd)
	}

	type wtEntry struct {
		ID             string
		Selector       string
		RepoID         string
		Path           string
		DisplayName    string
		WorkspaceKind  string
		IsMainWorktree bool
		IsActive       bool
		HasActivity    bool
		BotHome        bool
	}
	var wts []wtEntry

	// Prefer `orca worktree ps --json` because it includes BOTH git worktrees AND folder-workspaces (`folder:...`),
	// along with `isActive` and canonical `address.worktree` selectors!
	if raw, _, err := runCmdSplitOutput(ctx, "", "", exePath, "worktree", "ps", "--json"); err == nil {
		var psResp struct {
			Result struct {
				Worktrees []struct {
					WorkspaceKind          string `json:"workspaceKind"`
					WorktreeID             string `json:"worktreeId"`
					RepoID                 string `json:"repoId"`
					Path                   string `json:"path"`
					DisplayName            string `json:"displayName"`
					Repo                   string `json:"repo"`
					IsMainWorktree         bool   `json:"isMainWorktree"`
					IsActive               bool   `json:"isActive"`
					HasHostSidebarActivity bool   `json:"hasHostSidebarActivity"`
					BotHome                bool   `json:"botHome"`
					IsArchived             bool   `json:"isArchived"`
					Address                struct {
						Worktree string `json:"worktree"`
					} `json:"address"`
				} `json:"worktrees"`
			} `json:"result"`
		}
		if json.Unmarshal(raw, &psResp) == nil {
			for _, w := range psResp.Result.Worktrees {
				if w.IsArchived || w.WorktreeID == "" {
					continue
				}
				sel := strings.TrimSpace(w.Address.Worktree)
				if sel == "" {
					if strings.HasPrefix(w.WorktreeID, "folder:") {
						sel = w.WorktreeID
					} else {
						sel = "id:" + w.WorktreeID
					}
				}
				lbl := w.DisplayName
				if lbl == "" {
					lbl = w.Repo
				}
				if lbl == "" && w.Path != "" {
					lbl = filepath.Base(w.Path)
				}
				wts = append(wts, wtEntry{
					ID:             w.WorktreeID,
					Selector:       sel,
					RepoID:         w.RepoID,
					Path:           w.Path,
					DisplayName:    lbl,
					WorkspaceKind:  w.WorkspaceKind,
					IsMainWorktree: w.IsMainWorktree,
					IsActive:       w.IsActive,
					HasActivity:    w.HasHostSidebarActivity,
					BotHome:        w.BotHome,
				})
			}
		}
	}
	// Fallback to `orca worktree list --json` on older Orca versions
	if len(wts) == 0 {
		if raw, _, err := runCmdSplitOutput(ctx, "", "", exePath, "worktree", "list", "--json"); err == nil {
			var resp struct {
				Result struct {
					Worktrees []struct {
						ID             string `json:"id"`
						RepoID         string `json:"repoId"`
						Path           string `json:"path"`
						DisplayName    string `json:"displayName"`
						IsMainWorktree bool   `json:"isMainWorktree"`
					} `json:"worktrees"`
				} `json:"result"`
			}
			if json.Unmarshal(raw, &resp) == nil {
				for _, w := range resp.Result.Worktrees {
					if w.ID == "" {
						continue
					}
					lbl := w.DisplayName
					if lbl == "" && w.Path != "" {
						lbl = filepath.Base(w.Path)
					}
					wts = append(wts, wtEntry{
						ID:             w.ID,
						Selector:       "id:" + w.ID,
						RepoID:         w.RepoID,
						Path:           w.Path,
						DisplayName:    lbl,
						IsMainWorktree: w.IsMainWorktree,
					})
				}
			}
		}
	}

	isGitRepo := func(dir string) bool {
		if strings.TrimSpace(dir) == "" {
			return false
		}
		_, err := os.Stat(filepath.Join(dir, ".git"))
		return err == nil
	}
	wtRank := func(w wtEntry) int {
		score := 0
		if w.IsActive {
			score += 100
		}
		if w.HasActivity {
			score += 50
		}
		if w.WorkspaceKind == "folder-workspace" {
			score += 10
		}
		return score
	}

	// 1a. Exact match on RepoPath or WorkDir (prefer active/sidebar-visible workspace; skip main worktree for git repos so Step 1b can create a clean isolated Orca worktree)
	for _, cand := range candidates {
		nc := normWinPath(cand)
		candIsGit := isGitRepo(cand)
		var best *wtEntry
		bestScore := -1
		for i := range wts {
			wt := &wts[i]
			if wt.BotHome || normWinPath(wt.Path) != nc {
				continue
			}
			if candIsGit && wt.IsMainWorktree {
				continue
			}
			if sc := wtRank(*wt); sc > bestScore {
				bestScore = sc
				best = wt
			}
		}
		if best != nil {
			return orcaLaunchTarget{WorktreeSelector: best.Selector, DisplayWorkspace: best.DisplayName}
		}
	}

	// 1b. If RepoPath is a registered git repo in Orca, create a dedicated visible Orca worktree under it
	if rp := strings.TrimSpace(spec.RepoPath); rp != "" && isGitRepo(rp) {
		if raw, _, err := runCmdSplitOutput(ctx, "", "", exePath, "repo", "list", "--json"); err == nil {
			var rResp struct {
				Result struct {
					Repos []struct {
						ID          string `json:"id"`
						Path        string `json:"path"`
						DisplayName string `json:"displayName"`
						Kind        string `json:"kind"`
					} `json:"repos"`
				} `json:"result"`
			}
			if json.Unmarshal(raw, &rResp) == nil {
				nrp := normWinPath(rp)
				for _, r := range rResp.Result.Repos {
					if normWinPath(r.Path) == nrp && r.Kind != "folder" && r.ID != "" {
						lbl := r.DisplayName
						if lbl == "" {
							lbl = filepath.Base(r.Path)
						}
						return orcaLaunchTarget{GitRepoID: r.ID, DisplayWorkspace: lbl}
					}
				}
			}
		}
	}

	// 1c. Closest registered ancestor workspace in Orca Desktop (e.g. D:\mywork\starhelm -> D:\mywork)
	var bestWT *wtEntry
	bestLen := -1
	bestScore := -1
	for _, cand := range candidates {
		for i := range wts {
			wt := &wts[i]
			if wt.BotHome || wt.Path == "" {
				continue
			}
			if isPathInside(cand, wt.Path) {
				l := len(wt.Path)
				sc := wtRank(*wt)
				if l > bestLen || (l == bestLen && sc > bestScore) {
					bestLen = l
					bestScore = sc
					bestWT = wt
				}
			}
		}
	}
	if bestWT != nil {
		return orcaLaunchTarget{WorktreeSelector: bestWT.Selector, DisplayWorkspace: bestWT.DisplayName}
	}

	// 1d. For non-code tasks without a chosen repo, prefer the user's currently active non-bot workspace in Orca
	// so the session opens RIGHT where the user is looking instead of hiding in an unfamiliar temp folder!
	if strings.TrimSpace(spec.RepoPath) == "" {
		var bestActive *wtEntry
		bestActScore := -1
		for i := range wts {
			wt := &wts[i]
			if wt.BotHome {
				continue
			}
			if sc := wtRank(*wt); sc > bestActScore {
				bestActScore = sc
				bestActive = wt
			}
		}
		if bestActive != nil {
			return orcaLaunchTarget{WorktreeSelector: bestActive.Selector, DisplayWorkspace: bestActive.DisplayName}
		}
	}

	// 2. Register a clean folder/git workspace in Orca Desktop so the session is visible in Orca's sidebar!
	regPath := strings.TrimSpace(spec.RepoPath)
	regKind := "folder"
	if regPath != "" {
		if isGitRepo(regPath) {
			regKind = "git"
		}
	} else if wd := strings.TrimSpace(spec.WorkDir); wd != "" {
		parent := filepath.Dir(filepath.Dir(wd))
		if strings.EqualFold(filepath.Base(parent), "tasks") {
			regPath = parent
		} else {
			regPath = wd
		}
	}
	if regPath != "" {
		if raw, _, err := runCmdSplitOutput(ctx, "", "", exePath, "repo", "add", "--path", regPath, "--kind", regKind, "--json"); err == nil {
			var addResp struct {
				Result struct {
					Repo struct {
						ID          string `json:"id"`
						DisplayName string `json:"displayName"`
					} `json:"repo"`
					Worktree struct {
						ID string `json:"id"`
					} `json:"worktree"`
				} `json:"result"`
			}
			if json.Unmarshal(raw, &addResp) == nil {
				lbl := addResp.Result.Repo.DisplayName
				if lbl == "" {
					lbl = filepath.Base(regPath)
				}
				if regKind == "git" && addResp.Result.Repo.ID != "" {
					return orcaLaunchTarget{GitRepoID: addResp.Result.Repo.ID, DisplayWorkspace: lbl}
				}
				if addResp.Result.Worktree.ID != "" {
					return orcaLaunchTarget{WorktreeSelector: "id:" + addResp.Result.Worktree.ID, DisplayWorkspace: lbl}
				}
			}
		}
		return orcaLaunchTarget{WorktreeSelector: "path:" + regPath, DisplayWorkspace: filepath.Base(regPath)}
	}
	return orcaLaunchTarget{DisplayWorkspace: "Orca 默认工作区"}
}

// resolveDefaultOrcaAgent reads Orca's installed agent list and selects the user's configured default
// (e.g. antigravity or claude), falling back to claude if none is marked default.
func resolveDefaultOrcaAgent(ctx context.Context, exePath string) string {
	cCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, _, err := runCmdSplitOutput(cCtx, "", "", exePath, "agent", "installed", "--json")
	if err != nil {
		return "claude"
	}
	var resp struct {
		Result struct {
			Agents []struct {
				ID      string `json:"id"`
				Default bool   `json:"default"`
			} `json:"agents"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &resp) == nil {
		for _, a := range resp.Result.Agents {
			if a.Default && strings.TrimSpace(a.ID) != "" {
				return strings.TrimSpace(a.ID)
			}
		}
		if len(resp.Result.Agents) > 0 && strings.TrimSpace(resp.Result.Agents[0].ID) != "" {
			return strings.TrimSpace(resp.Result.Agents[0].ID)
		}
	}
	return "claude"
}

// ensureOrcaRunning checks `orca status --json` and wakes Orca Desktop via `orca open` if it is currently closed.
func ensureOrcaRunning(ctx context.Context, exePath string) {
	sCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	raw, _, err := runCmdSplitOutput(sCtx, "", "", exePath, "status", "--json")
	cancel()
	if err == nil {
		var st struct {
			Result struct {
				App struct {
					Running bool `json:"running"`
				} `json:"app"`
				Runtime struct {
					Reachable bool `json:"reachable"`
				} `json:"runtime"`
			} `json:"result"`
		}
		if json.Unmarshal(raw, &st) == nil && st.Result.App.Running && st.Result.Runtime.Reachable {
			return
		}
	}
	oCtx, oCancel := context.WithTimeout(ctx, 12*time.Second)
	_, _, _ = runCmdSplitOutput(oCtx, "", "", exePath, "open")
	oCancel()
}

// resolveOrcaTerminalMeta queries `orca terminal show --terminal <termID> --json` to extract exact
// `paneKey` (`tabId:leafId` or `recordedPaneKey` when tab is background/orphaned) and `worktreeId`,
// enabling 100% accurate multi-task correlation in shared workspaces!
func resolveOrcaTerminalMeta(ctx context.Context, exePath, termID string) (paneKey, worktreeID string) {
	if termID == "" || strings.HasPrefix(termID, "orca_session_id:") {
		return "", ""
	}
	cCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	raw, _, err := runCmdSplitOutput(cCtx, "", "", exePath, "terminal", "show", "--terminal", termID, "--json")
	if err != nil {
		return "", ""
	}
	var resp struct {
		Result struct {
			Terminal struct {
				TabID           string `json:"tabId"`
				LeafID          string `json:"leafId"`
				RecordedPaneKey string `json:"recordedPaneKey"`
				WorktreeID      string `json:"worktreeId"`
			} `json:"terminal"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &resp) == nil {
		t := resp.Result.Terminal
		if t.RecordedPaneKey != "" && (t.TabID == "" || strings.HasPrefix(t.TabID, "pty:")) {
			paneKey = t.RecordedPaneKey
		} else if t.TabID != "" && t.LeafID != "" {
			paneKey = t.TabID + ":" + t.LeafID
		} else if t.RecordedPaneKey != "" {
			paneKey = t.RecordedPaneKey
		}
		worktreeID = t.WorktreeID
	}
	return paneKey, worktreeID
}

func buildOrcaLaunchArgs(spec RunSpec, promptArg string, target orcaLaunchTarget, defaultAgent string) []string {
	custom := splitCustomArgs(spec.CustomArgs)
	hasFlag := func(flag string) bool {
		for _, a := range custom {
			if a == flag || strings.HasPrefix(a, flag+"=") {
				return true
			}
		}
		return false
	}
	if strings.TrimSpace(defaultAgent) == "" {
		defaultAgent = "claude"
	}

	var args []string
	if target.GitRepoID != "" {
		tPart := spec.TaskID
		if len(tPart) > 16 {
			tPart = tPart[:16]
		}
		rPart := spec.RunID
		if len(rPart) > 10 {
			rPart = rPart[len(rPart)-10:]
		}
		slug := "starhelm-" + tPart
		if rPart != "" {
			slug += "-" + rPart
		}
		if len(slug) > 36 {
			slug = slug[:36]
		}
		args = []string{"worktree", "create", "--repo", "id:" + target.GitRepoID, "--name", slug}
		if !hasFlag("--activate") {
			args = append(args, "--activate")
		}
	} else {
		args = []string{"agent", "launch"}
		if target.WorktreeSelector != "" && !hasFlag("--worktree") {
			args = append(args, "--worktree", target.WorktreeSelector)
		}
		if !hasFlag("--focus") {
			args = append(args, "--focus")
		}
	}
	if !hasFlag("--agent") {
		args = append(args, "--agent", defaultAgent)
	}
	if !hasFlag("--surface") {
		args = append(args, "--surface", "terminal")
	}
	if m := strings.TrimSpace(spec.Model); m != "" && !hasFlag("--model") {
		args = append(args, "--model", m)
		if ef := strings.TrimSpace(spec.Effort); ef != "" && !hasFlag("--effort") {
			args = append(args, "--effort", ef)
		}
	}
	if promptArg != "" {
		args = append(args, "--prompt", promptArg)
	}
	args = append(args, "--json")
	if len(custom) > 0 {
		args = append(args, custom...)
	}
	return args
}

func isOrcaChatSurfaceRequested(customArgs string) bool {
	parts := splitCustomArgs(customArgs)
	for i, a := range parts {
		if strings.EqualFold(a, "--surface=chat") {
			return true
		}
		if strings.EqualFold(a, "--surface") && i+1 < len(parts) && strings.EqualFold(parts[i+1], "chat") {
			return true
		}
	}
	return false
}

type orcaLaunchInfo struct {
	TerminalHandle string
	OrcaSessionID  string
	WorktreeID     string
	WorktreePath   string
	BranchName     string
	PaneKey        string
}

func extractOrcaLaunchInfo(raw []byte) orcaLaunchInfo {
	var info orcaLaunchInfo
	info.TerminalHandle = extractOrcaTerminalHandle(raw)
	var parsed map[string]any
	if json.Unmarshal(raw, &parsed) != nil {
		return info
	}
	applyOutcome := func(outcome map[string]any) {
		if outcome == nil {
			return
		}
		if sid, ok := outcome["orcaSessionId"].(string); ok && sid != "" && info.OrcaSessionID == "" {
			info.OrcaSessionID = sid
		}
		if pk, ok := outcome["paneKey"].(string); ok && pk != "" && info.PaneKey == "" {
			info.PaneKey = pk
		}
		if wtID, ok := outcome["worktreeId"].(string); ok && wtID != "" && info.WorktreeID == "" {
			info.WorktreeID = wtID
		}
	}
	if res, ok := parsed["result"].(map[string]any); ok {
		if wt, ok := res["worktree"].(map[string]any); ok {
			info.WorktreeID, _ = wt["id"].(string)
			info.WorktreePath, _ = wt["path"].(string)
			info.BranchName, _ = wt["branch"].(string)
		}
		if wtID, ok := res["worktreeId"].(string); ok && wtID != "" && info.WorktreeID == "" {
			info.WorktreeID = wtID
		}
		if wp, ok := res["worktreePath"].(string); ok && wp != "" && info.WorktreePath == "" {
			info.WorktreePath = wp
		}
		if sid, ok := res["orcaSessionId"].(string); ok && sid != "" && info.OrcaSessionID == "" {
			info.OrcaSessionID = sid
		}
		// `orca agent launch --json` puts outcome directly under `result.outcome`
		if outcome, ok := res["outcome"].(map[string]any); ok {
			applyOutcome(outcome)
		}
		// `orca worktree create --agent --json` puts outcome under `result.launch.outcome`
		if launch, ok := res["launch"].(map[string]any); ok {
			if sid, ok := launch["orcaSessionId"].(string); ok && sid != "" && info.OrcaSessionID == "" {
				info.OrcaSessionID = sid
			}
			if outcome, ok := launch["outcome"].(map[string]any); ok {
				applyOutcome(outcome)
			}
		}
	}
	return info
}

func (o *orcaSession) isStopped() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.aborted || o.detached
}

func (o *orcaSession) run() {
	defer o.cancel()
	emitStep := func(kind, title string) {
		if o.isStopped() {
			return
		}
		o.emit(AgentEvent{Kind: EventStep, Step: &domain.StepEvent{
			TaskID: o.spec.TaskID, RunID: o.spec.RunID, Timestamp: time.Now().Local().Format("15:04:05"),
			Kind: kind, Title: title, CreatedAt: time.Now().UTC(),
		}})
	}

	// Re-attach directly to an existing Orca session when recovering after restart or sending rework/follow-up.
	if existingSID := strings.TrimSpace(o.spec.ResumeSessionID); existingSID != "" {
		o.mu.Lock()
		o.sessionID = existingSID
		o.mu.Unlock()
		rp := strings.TrimSpace(o.spec.ResumePrompt)
		reattachNoPrompt := rp == ""
		if strings.HasPrefix(existingSID, "orca_session_id:") {
			emitStep("OUT", "已重连 Orca 桌面端对话会话："+existingSID)
			o.watchOrcaAgent(orcaLaunchInfo{OrcaSessionID: strings.TrimPrefix(existingSID, "orca_session_id:")}, 0, "", reattachNoPrompt, emitStep)
			return
		}
		emitStep("OUT", "已重连 Orca 桌面端会话终端："+existingSID)
		pk, wtID := resolveOrcaTerminalMeta(o.ctx, o.spec.ExecutablePath, existingSID)
		info := orcaLaunchInfo{TerminalHandle: existingSID, PaneKey: pk, WorktreeID: wtID}
		baseSt := o.queryOrcaAgentState(info)
		if rp != "" {
			sCtx, sCancel := context.WithTimeout(o.ctx, 10*time.Second)
			sendErr := o.SendInput(sCtx, rp)
			sCancel()
			if sendErr != nil {
				if !o.isStopped() {
					o.emit(AgentEvent{Kind: EventFailed, Error: "Orca 原终端已不可达，无法续发指令：" + sendErr.Error()})
				}
				return
			}
		}
		o.watchTerminal(existingSID, info, baseSt.UpdatedAt, baseSt.LastAssistantMessage, reattachNoPrompt, emitStep)
		return
	}

	emitStep("TOOL", "Orca · 检查桌面端运行状态并定位工作区")
	cleanPrompt := strings.TrimSpace(o.spec.Prompt)
	promptArg := ""
	var tempPromptFile string
	// Pass concise prompts directly so Orca shows the natural user prompt & clean conversation title without extra file-read hops!
	if len([]rune(cleanPrompt)) <= 1800 {
		promptArg = cleanPrompt
	} else {
		titlePrefix := ""
		if tt := strings.TrimSpace(o.spec.TaskTitle); tt != "" {
			titlePrefix = fmt.Sprintf("任务：《%s》。", truncateLine(tt, 60))
		}
		if o.spec.AttachDir != "" {
			_ = os.MkdirAll(o.spec.AttachDir, 0o755)
			pFile := filepath.Join(o.spec.AttachDir, "starhelm-prompt.md")
			if err := os.WriteFile(pFile, []byte(cleanPrompt), 0o600); err == nil {
				promptArg = titlePrefix + "请阅读并执行：" + pFile
			}
		}
		if promptArg == "" {
			if tf, err := os.CreateTemp("", "starhelm-orca-prompt-*.md"); err == nil {
				_, wErr := tf.WriteString(cleanPrompt)
				cErr := tf.Close()
				if wErr == nil && cErr == nil {
					tempPromptFile = tf.Name()
					promptArg = titlePrefix + "请阅读并执行：" + tempPromptFile
				} else {
					_ = os.Remove(tf.Name())
				}
			}
		}
		if promptArg == "" {
			promptArg = truncateLine(cleanPrompt, 4000)
		}
	}
	if tempPromptFile != "" {
		defer func() {
			o.mu.Lock()
			det := o.detached
			o.mu.Unlock()
			if !det {
				_ = os.Remove(tempPromptFile)
			}
		}()
	}

	lCtx, lCancel := context.WithTimeout(o.ctx, 45*time.Second)
	defer lCancel()
	o.mu.Lock()
	spec := o.spec
	o.mu.Unlock()
	if o.isStopped() {
		return
	}
	ensureOrcaRunning(lCtx, spec.ExecutablePath)
	if o.isStopped() {
		return
	}
	defaultAgent := resolveDefaultOrcaAgent(lCtx, spec.ExecutablePath)
	target := resolveOrcaDesktopTarget(lCtx, spec.ExecutablePath, spec)
	if o.isStopped() {
		return
	}
	// For terminal surface (default), launch Orca WITHOUT --prompt so Orca spawns the EXACT clean CLI command
	// (e.g. `agy --dangerously-skip-permissions` with zero `--prompt-interactive`), then wait for TUI ready and
	// type the prompt via `orca terminal send --enter` just like real human input!
	launchPromptArg := ""
	if isOrcaChatSurfaceRequested(spec.CustomArgs) {
		launchPromptArg = promptArg
	}
	launchStartMs := time.Now().UnixMilli()
	args := buildOrcaLaunchArgs(spec, launchPromptArg, target, defaultAgent)
	cmd := exec.CommandContext(lCtx, spec.ExecutablePath, args...)
	if spec.WorkDir != "" {
		cmd.Dir = spec.WorkDir
	}
	outBuf := &limitedBuffer{max: 512 * 1024}
	errBuf := &limitedBuffer{max: 128 * 1024}
	cmd.Stdout = outBuf
	cmd.Stderr = errBuf
	configureCmdLifecycle(cmd)
	if err := cmd.Start(); err != nil {
		if !o.isStopped() {
			o.emit(AgentEvent{Kind: EventFailed, Error: fmt.Sprintf("Orca 启动失败: %v", err)})
		}
		return
	}
	o.mu.Lock()
	if o.aborted || o.detached {
		o.mu.Unlock()
		if cmd.Process != nil {
			_ = killProcessTree(cmd.Process.Pid)
		}
		_ = cmd.Wait()
		return
	}
	o.cmd = cmd
	o.mu.Unlock()

	err := cmd.Wait()
	o.mu.Lock()
	stopped := o.aborted || o.detached
	o.cmd = nil
	o.mu.Unlock()
	if stopped {
		return
	}
	out := outBuf.Bytes()
	if err != nil {
		detail := formatCmdErrDetail(out, errBuf.Bytes())
		o.emit(AgentEvent{Kind: EventFailed, Error: fmt.Sprintf("Orca 启动失败: %s (%v)", truncateLine(detail, 220), err)})
		return
	}
	info := extractOrcaLaunchInfo(out)
	if info.WorktreeID == "" && strings.HasPrefix(target.WorktreeSelector, "id:") {
		info.WorktreeID = strings.TrimPrefix(target.WorktreeSelector, "id:")
	}
	termID := info.TerminalHandle
	if termID != "" {
		o.mu.Lock()
		if o.aborted || o.detached {
			o.mu.Unlock()
			return
		}
		o.sessionID = termID
		o.mu.Unlock()
		// Emit SessionID (+ Orca-created WorktreePath/BranchName if any) IMMEDIATELY so OpenInDesktopApp works right away!
		o.emit(AgentEvent{Kind: EventSessionID, SessionID: termID, WorkspacePath: info.WorktreePath, BranchName: info.BranchName})
		if info.PaneKey == "" {
			pk, wtID := resolveOrcaTerminalMeta(o.ctx, spec.ExecutablePath, termID)
			if pk != "" {
				info.PaneKey = pk
			}
			if wtID != "" && info.WorktreeID == "" {
				info.WorktreeID = wtID
			}
		}
		if tt := strings.TrimSpace(spec.TaskTitle); tt != "" {
			shortTitle := truncateLine(tt, 48)
			rCtx, rCancel := context.WithTimeout(o.ctx, 4*time.Second)
			_, _, _ = runCmdSplitOutput(rCtx, "", "", spec.ExecutablePath, "terminal", "rename", "--terminal", termID, "--title", shortTitle)
			rCancel()
			pCtx, pCancel := context.WithTimeout(o.ctx, 4*time.Second)
			_, _, _ = runCmdSplitOutput(pCtx, "", "", spec.ExecutablePath, "terminal", "set-pane-title", "--terminal", termID, "--title", shortTitle)
			pCancel()
		}
		// Ensure the newly launched terminal tab is revealed & attached (non-orphaned) in Orca Desktop's tab strip.
		swCtx, swCancel := context.WithTimeout(o.ctx, 4*time.Second)
		_, _, _ = runCmdSplitOutput(swCtx, "", "", spec.ExecutablePath, "terminal", "switch", "--terminal", termID)
		swCancel()

		// Deliver initial prompt via simulated real typing (bracketed-paste + Enter) after waiting for TUI idle!
		if launchPromptArg == "" && promptArg != "" {
			emitStep("TOOL", "Orca · 等待智能体界面就绪并模拟真实输入")
			wCtx, wCancel := context.WithTimeout(o.ctx, 25*time.Second)
			_, _, _ = runCmdSplitOutput(wCtx, "", "", spec.ExecutablePath, "terminal", "wait", "--terminal", termID, "--for", "tui-idle", "--timeout-ms", "22000", "--json")
			wCancel()
			if o.isStopped() {
				return
			}
			launchStartMs = time.Now().UnixMilli()
			sendPrompt := func() error {
				sCtx, sCancel := context.WithTimeout(o.ctx, 18*time.Second)
				defer sCancel()
				sOut, sErrOut, sErr := runCmdSplitOutput(sCtx, "", "", spec.ExecutablePath, "terminal", "send", "--terminal", termID, "--text", promptArg, "--enter", "--wait-submit", "8", "--json")
				if sErr != nil {
					return fmt.Errorf("%s (%v)", truncateLine(formatCmdErrDetail(sOut, sErrOut), 180), sErr)
				}
				return nil
			}
			if sErr := sendPrompt(); sErr != nil && !o.isStopped() {
				select {
				case <-o.ctx.Done():
					return
				case <-time.After(2 * time.Second):
				}
				if sErr2 := sendPrompt(); sErr2 != nil {
					if !o.isStopped() {
						o.emit(AgentEvent{Kind: EventFailed, Error: "向 Orca 终端发送任务内容失败：" + sErr2.Error()})
					}
					return
				}
			}
		}

		emitStep("OUT", fmt.Sprintf("Orca 桌面端已打开可见会话（工作区：%s · 引擎：%s · 终端：%s），可随时切到 Orca 继续对话", target.DisplayWorkspace, defaultAgent, termID))
		o.watchTerminal(termID, info, launchStartMs, "", false, emitStep)
		return
	}
	if info.OrcaSessionID != "" {
		sid := "orca_session_id:" + info.OrcaSessionID
		o.mu.Lock()
		if o.aborted || o.detached {
			o.mu.Unlock()
			return
		}
		o.sessionID = sid
		o.mu.Unlock()
		o.emit(AgentEvent{Kind: EventSessionID, SessionID: sid, WorkspacePath: info.WorktreePath, BranchName: info.BranchName})
		emitStep("OUT", fmt.Sprintf("Orca 桌面端已打开可见对话（工作区：%s · 会话：%s），可直接在 Orca 客户端查看/继续对话", target.DisplayWorkspace, info.OrcaSessionID))
		o.watchOrcaAgent(info, launchStartMs, "", false, emitStep)
		return
	}
	o.emit(AgentEvent{Kind: EventFailed, Error: "Orca 未返回有效终端句柄或会话 ID：" + truncateLine(string(out), 220)})
}

// extractOrcaTerminalHandle parses `orca worktree create --json` (`result.launch.outcome.handle`),
// `orca agent launch --json` (`result.outcome.handle`), and legacy (`result.agentTerminalHandle` / `terminalId`) receipts.
// Never falls back to top-level JSON-RPC envelope `"id"` (which is a random request UUID, not a terminal handle).
func extractOrcaTerminalHandle(raw []byte) string {
	var parsed map[string]any
	if json.Unmarshal(raw, &parsed) != nil {
		return ""
	}
	if res, ok := parsed["result"].(map[string]any); ok {
		if launch, ok := res["launch"].(map[string]any); ok {
			if outcome, ok := launch["outcome"].(map[string]any); ok {
				if h, ok := outcome["handle"].(string); ok && h != "" {
					return h
				}
			}
		}
		if outcome, ok := res["outcome"].(map[string]any); ok {
			if h, ok := outcome["handle"].(string); ok && h != "" {
				return h
			}
		}
		if termObj, ok := res["terminal"].(map[string]any); ok {
			if h, ok := termObj["handle"].(string); ok && h != "" {
				return h
			}
		}
		for _, k := range []string{"agentTerminalHandle", "terminalId", "handle"} {
			if h, ok := res[k].(string); ok && h != "" {
				return h
			}
		}
	}
	for _, k := range []string{"terminalId", "handle"} {
		if sid, ok := parsed[k].(string); ok && sid != "" {
			return sid
		}
	}
	return ""
}

type orcaAgentStatus struct {
	Found                bool
	ExactMatch           bool
	State                string
	LastAssistantMessage string
	OrcaSessionID        string
	UpdatedAt            int64
}

func queryOrcaAgentStateOnce(ctx context.Context, exePath string, info orcaLaunchInfo) orcaAgentStatus {
	cCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	raw, _, err := runCmdSplitOutput(cCtx, "", "", exePath, "agent", "list", "--json")
	if err != nil {
		return orcaAgentStatus{}
	}
	var resp struct {
		Result struct {
			Agents []struct {
				OrcaSessionID        string `json:"orcaSessionId"`
				State                string `json:"state"`
				WorktreeID           string `json:"worktreeId"`
				PaneKey              string `json:"paneKey"`
				LastAssistantMessage string `json:"lastAssistantMessage"`
				UpdatedAt            int64  `json:"updatedAt"`
			} `json:"agents"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return orcaAgentStatus{}
	}
	for _, a := range resp.Result.Agents {
		if (info.OrcaSessionID != "" && a.OrcaSessionID == info.OrcaSessionID) ||
			(info.PaneKey != "" && a.PaneKey == info.PaneKey) {
			return orcaAgentStatus{Found: true, ExactMatch: true, State: strings.ToLower(a.State), LastAssistantMessage: strings.TrimSpace(a.LastAssistantMessage), OrcaSessionID: a.OrcaSessionID, UpdatedAt: a.UpdatedAt}
		}
	}
	if info.WorktreeID != "" && info.PaneKey == "" && info.OrcaSessionID == "" {
		matchIdx := -1
		matchCnt := 0
		for i, a := range resp.Result.Agents {
			if a.WorktreeID == info.WorktreeID {
				matchIdx = i
				matchCnt++
			}
		}
		if matchCnt == 1 && matchIdx >= 0 {
			a := resp.Result.Agents[matchIdx]
			return orcaAgentStatus{Found: true, ExactMatch: false, State: strings.ToLower(a.State), LastAssistantMessage: strings.TrimSpace(a.LastAssistantMessage), OrcaSessionID: a.OrcaSessionID, UpdatedAt: a.UpdatedAt}
		}
	}
	return orcaAgentStatus{}
}

func (o *orcaSession) queryOrcaAgentState(info orcaLaunchInfo) orcaAgentStatus {
	return queryOrcaAgentStateOnce(o.ctx, o.spec.ExecutablePath, info)
}

func (o *orcaSession) inSteerGrace() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return !o.steerGraceUntil.IsZero() && time.Now().Before(o.steerGraceUntil)
}

func (o *orcaSession) consumeSteerPending() (bool, int64, string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.steerPending {
		return false, 0, ""
	}
	o.steerPending = false
	return true, o.lastObsUpdatedAt, o.lastObsMsg
}

func (o *orcaSession) watchOrcaAgent(info orcaLaunchInfo, baseUpdatedAt int64, baseLastMsg string, reattachNoPrompt bool, emitStep func(string, string)) {
	sawWorking := false
	doneTicks := 0
	notFoundTicks := 0
	waitingNotified := false
	lastMsg := baseLastMsg
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-o.ctx.Done():
			return
		case <-ticker.C:
		}
		if o.isStopped() {
			return
		}
		if steered, obsTs, obsMsg := o.consumeSteerPending(); steered {
			baseUpdatedAt = obsTs
			baseLastMsg = obsMsg
			sawWorking = false
			doneTicks = 0
			reattachNoPrompt = false
		}
		st := o.queryOrcaAgentState(info)
		if !st.Found {
			notFoundTicks++
			if sawWorking && notFoundTicks >= 5 {
				if !o.isStopped() {
					if waitingNotified {
						o.emit(AgentEvent{Kind: EventCheckpointCleared})
					}
					o.emit(AgentEvent{Kind: EventCompleted, Summary: "Orca 桌面端对话会话已结束，请核对成果并验收。"})
				}
				return
			}
			if !sawWorking && notFoundTicks >= 20 {
				if !o.isStopped() {
					o.emit(AgentEvent{Kind: EventFailed, Error: "在 Orca 桌面端中未找到对应的对话会话，请检查 Orca 是否运行正常。"})
				}
				return
			}
			continue
		}
		notFoundTicks = 0
		o.mu.Lock()
		o.lastObsUpdatedAt = st.UpdatedAt
		o.lastObsMsg = st.LastAssistantMessage
		o.mu.Unlock()
		if st.LastAssistantMessage != "" && st.LastAssistantMessage != lastMsg {
			lastMsg = st.LastAssistantMessage
			emitStep("OUT", truncateLine(lastMsg, 320))
		}
		switch st.State {
		case "working", "running":
			sawWorking = true
			doneTicks = 0
			if waitingNotified {
				waitingNotified = false
				o.emit(AgentEvent{Kind: EventCheckpointCleared})
			}
			o.emit(AgentEvent{Kind: EventHeartbeat})
		case "waiting", "needs_input", "approval":
			sawWorking = true
			doneTicks = 0
			if !waitingNotified {
				waitingNotified = true
				o.emit(AgentEvent{
					Kind: EventCheckpoint,
					Checkpoint: &domain.Checkpoint{
						ID:        "cp_" + uuid.NewString()[:8],
						TaskID:    o.spec.TaskID,
						RunID:     o.spec.RunID,
						Kind:      "question",
						Title:     "Orca 对话等待你回复或确认",
						Prompt:    "Orca 桌面端对话正在等待你的确认，请点击「在 Orca 桌面端查看会话」直接回复。",
						CreatedAt: time.Now().UTC(),
					},
				})
			}
		case "done", "idle":
			if o.inSteerGrace() {
				doneTicks = 0
				continue
			}
			if waitingNotified {
				waitingNotified = false
				o.emit(AgentEvent{Kind: EventCheckpointCleared})
			}
			doneTicks++
			fastAdvanced := (st.ExactMatch && st.UpdatedAt > baseUpdatedAt) || (lastMsg != "" && lastMsg != baseLastMsg)
			if (sawWorking && doneTicks >= 1) || (reattachNoPrompt && doneTicks >= 2) || (fastAdvanced && doneTicks >= 2) {
				sum := truncateLine(lastMsg, 400)
				if sum == "" {
					sum = "Orca 桌面端本轮对话已完成，你可以直接在 Orca 桌面端继续追问或在星舵验收。"
				}
				o.emit(AgentEvent{Kind: EventCompleted, Summary: sum})
				return
			}
		}
	}
}

func (o *orcaSession) watchTerminal(termID string, info orcaLaunchInfo, baseUpdatedAt int64, baseLastMsg string, reattachNoPrompt bool, emitStep func(string, string)) {
	var lastTail string
	var lastAgentMsg = baseLastMsg
	sawWorking := false
	observedTailChange := false
	doneTicks := 0
	waitingNotified := false
	consecErrs := 0
	pollCount := 0
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-o.ctx.Done():
			return
		case <-ticker.C:
		}
		if o.isStopped() {
			return
		}
		// Consume any live steer atomically so Turn 1 finishing later cannot falsely complete Turn 2!
		if steered, obsTs, obsMsg := o.consumeSteerPending(); steered {
			baseUpdatedAt = obsTs
			baseLastMsg = obsMsg
			sawWorking = false
			observedTailChange = false
			doneTicks = 0
			reattachNoPrompt = false
		}
		pollCount++
		ctx, cancel := context.WithTimeout(o.ctx, 5*time.Second)
		raw, errOut, err := runCmdSplitOutput(ctx, "", "", o.spec.ExecutablePath, "terminal", "read", "--terminal", termID, "--screen", "--json")
		cancel()
		if o.isStopped() {
			return
		}
		if err != nil {
			consecErrs++
			if consecErrs >= 3 {
				detail := formatCmdErrDetail(raw, errOut)
				low := strings.ToLower(detail + " " + err.Error())
				if strings.Contains(low, "terminal not found") || strings.Contains(low, "terminal exited") || strings.Contains(low, "terminal closed") || strings.Contains(low, "stale terminal") || strings.Contains(low, "terminal_handle_stale") {
					if waitingNotified {
						o.emit(AgentEvent{Kind: EventCheckpointCleared})
					}
					o.emit(AgentEvent{Kind: EventCompleted, Summary: "Orca 托管终端会话已结束，请核对工作区改动并验收。"})
				} else {
					o.emit(AgentEvent{Kind: EventFailed, Error: "Orca 终端读取连续失败：" + truncateLine(detail, 180)})
				}
				return
			}
			continue
		}
		var resp struct {
			Result struct {
				Terminal struct {
					Status string   `json:"status"`
					Tail   []string `json:"tail"`
				} `json:"terminal"`
			} `json:"result"`
		}
		if json.Unmarshal(raw, &resp) != nil {
			consecErrs++
			if consecErrs >= 4 {
				o.emit(AgentEvent{Kind: EventFailed, Error: "Orca 终端输出格式异常：" + truncateLine(string(raw), 160)})
				return
			}
			continue
		}
		consecErrs = 0
		if strings.EqualFold(resp.Result.Terminal.Status, "exited") {
			if waitingNotified {
				o.emit(AgentEvent{Kind: EventCheckpointCleared})
			}
			o.emit(AgentEvent{Kind: EventCompleted, Summary: "Orca 托管终端会话已结束，请核对工作区改动并验收。"})
			return
		}
		if tail := cleanOrcaTerminalTail(resp.Result.Terminal.Tail, 3); tail != "" && tail != lastTail {
			if lastTail != "" {
				observedTailChange = true
			}
			lastTail = tail
			emitStep("OUT", tail)
		}

		// Poll Orca's native agent turn state starting immediately at poll 1 (t=3s) and every 2nd poll thereafter
		// so fast turns (<6s) and restart re-attaches never deadlock!
		if pollCount == 1 || pollCount%2 == 0 {
			if info.PaneKey == "" {
				pk, wtID := resolveOrcaTerminalMeta(o.ctx, o.spec.ExecutablePath, termID)
				if pk != "" {
					info.PaneKey = pk
				}
				if wtID != "" && info.WorktreeID == "" {
					info.WorktreeID = wtID
				}
			}
			st := o.queryOrcaAgentState(info)
			if st.Found {
				o.mu.Lock()
				o.lastObsUpdatedAt = st.UpdatedAt
				o.lastObsMsg = st.LastAssistantMessage
				o.mu.Unlock()
				if st.ExactMatch && st.OrcaSessionID != "" && info.OrcaSessionID == "" {
					info.OrcaSessionID = st.OrcaSessionID
				}
				if st.LastAssistantMessage != "" && st.LastAssistantMessage != lastAgentMsg {
					lastAgentMsg = st.LastAssistantMessage
					emitStep("OUT", truncateLine(lastAgentMsg, 320))
				}
				switch st.State {
				case "working", "running":
					sawWorking = true
					doneTicks = 0
					if waitingNotified {
						waitingNotified = false
						o.emit(AgentEvent{Kind: EventCheckpointCleared})
					}
					o.emit(AgentEvent{Kind: EventHeartbeat})
				case "waiting", "needs_input", "approval":
					sawWorking = true
					doneTicks = 0
					if !waitingNotified {
						waitingNotified = true
						o.emit(AgentEvent{
							Kind: EventCheckpoint,
							Checkpoint: &domain.Checkpoint{
								ID:        "cp_" + uuid.NewString()[:8],
								TaskID:    o.spec.TaskID,
								RunID:     o.spec.RunID,
								Kind:      "question",
								Title:     "Orca 会话等待你回复或确认",
								Prompt:    "Orca 桌面端智能体正在等待你的回复；可直接在下方输入回复，或点击「在 Orca 桌面端查看会话」接管。",
								CreatedAt: time.Now().UTC(),
							},
						})
					}
				case "done", "idle":
					if o.inSteerGrace() {
						doneTicks = 0
						continue
					}
					if waitingNotified {
						waitingNotified = false
						o.emit(AgentEvent{Kind: EventCheckpointCleared})
					}
					doneTicks++
					fastAdvanced := (st.ExactMatch && st.UpdatedAt > baseUpdatedAt) || (lastAgentMsg != "" && lastAgentMsg != baseLastMsg)
					if (sawWorking && doneTicks >= 2) || (reattachNoPrompt && doneTicks >= 2) || (fastAdvanced && doneTicks >= 2) || (observedTailChange && doneTicks >= 3) {
						sum := truncateLine(lastAgentMsg, 400)
						if sum == "" {
							sum = "Orca 桌面端本轮执行已完成（会话标签页保持打开，可随时切回 Orca 继续对话）。"
						}
						o.emit(AgentEvent{Kind: EventCompleted, Summary: sum})
						return
					}
				}
			}
		}
	}
}

// =========================================================================
// 4. T3 Code Runner (Official `t3` CLI Thread Engine -> Visible in T3 Code Desktop)
// =========================================================================
type T3CodeRunner struct{}

func (t *T3CodeRunner) StationID() domain.StationID { return domain.StationT3Code }

func resolveT3CLIPath(hint string) string {
	lowBase := strings.ToLower(filepath.Base(strings.TrimSpace(hint)))
	if lowBase == "t3" || lowBase == "t3.cmd" || lowBase == "t3.exe" {
		return strings.TrimSpace(hint)
	}
	for _, cand := range []string{"t3.cmd", "t3.exe", "t3"} {
		if p, err := exec.LookPath(cand); err == nil {
			return p
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		for _, name := range []string{"t3.cmd", "t3.exe"} {
			p := filepath.Join(home, ".t3", "bin", name)
			if _, stErr := os.Stat(p); stErr == nil {
				return p
			}
		}
	}
	return ""
}

func (t *T3CodeRunner) Start(ctx context.Context, spec RunSpec, emit func(AgentEvent)) (SessionHandle, error) {
	if spec.ExecutablePath == "" {
		return nil, errors.New("T3 Code 未就绪")
	}
	if t3CLI := resolveT3CLIPath(spec.ExecutablePath); t3CLI != "" {
		sub := spec
		sub.ExecutablePath = t3CLI
		sCtx, sCancel := context.WithCancel(context.Background())
		sess := &t3Session{
			spec:      sub,
			emit:      emit,
			sessionID: spec.ResumeSessionID,
			ctx:       sCtx,
			cancel:    sCancel,
		}
		go sess.run()
		return sess, nil
	}
	// Fallback when official `t3` CLI is unavailable on host
	for _, cand := range []string{"claude.cmd", "claude.exe", "claude"} {
		if claudePath, err := exec.LookPath(cand); err == nil {
			sub := spec
			sub.ExecutablePath = claudePath
			sess := &streamSession{
				spec:       sub,
				emit:       emit,
				detachable: true,
				sessionID:  spec.ResumeSessionID,
				buildArgs:  buildClaudeArgs,
			}
			go sess.runTurn(context.Background(), spec.Prompt, spec.ResumeSessionID)
			return sess, nil
		}
	}
	for _, cand := range []string{"agy.exe", "agy"} {
		if agyPath, err := exec.LookPath(cand); err == nil {
			sub := spec
			sub.ExecutablePath = agyPath
			sess := &streamSession{
				spec:        sub,
				emit:        emit,
				detachable:  true,
				sessionID:   spec.ResumeSessionID,
				buildArgs:   buildAgyArgs,
				formatStdin: FormatAgyStreamInput,
			}
			go sess.runTurn(context.Background(), spec.Prompt, spec.ResumeSessionID)
			return sess, nil
		}
	}
	return nil, errors.New("T3 Code 线程执行需要本机 t3 CLI（~/.t3/bin/t3.cmd）或 Claude/Antigravity CLI")
}

type t3Session struct {
	spec                 RunSpec
	emit                 func(AgentEvent)
	ctx                  context.Context
	cancel               context.CancelFunc
	mu                   sync.Mutex
	sessionID            string
	aborted              bool
	detached             bool
	cmd                  *exec.Cmd
	steerPending         bool
	steerGraceUntil      time.Time
	steerBaseRunCount    int
	steerBaselineID      string
	lastObservedRunCount int
	lastObservedRunID    string
}

func (s *t3Session) SessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID
}
func (s *t3Session) Detachable() bool { return true }
func (s *t3Session) isStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.aborted || s.detached
}
func (s *t3Session) Detach() error {
	s.mu.Lock()
	s.detached = true
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}
func (s *t3Session) Abort() error {
	s.mu.Lock()
	s.aborted = true
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}
func (s *t3Session) UpdateRunConfig(model, effort string, mode domain.PermissionMode, sandbox, agySettings string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.spec.Model = strings.TrimSpace(model)
	s.spec.Effort = strings.TrimSpace(effort)
	if mode != "" {
		s.spec.PermissionMode = mode
	}
	s.spec.Sandbox = strings.TrimSpace(sandbox)
}
func (s *t3Session) SendInput(ctx context.Context, text string) error {
	s.mu.Lock()
	if s.aborted || s.detached {
		s.mu.Unlock()
		return errors.New("T3 Code 线程会话已停止或已分离")
	}
	tid := s.sessionID
	exePath := s.spec.ExecutablePath
	obsCount := s.lastObservedRunCount
	obsRunID := s.lastObservedRunID
	s.mu.Unlock()

	if tid == "" {
		return errors.New("T3 Code 线程尚未就绪")
	}
	out, errOut, err := runCmdSplitOutput(ctx, "", text, exePath, "thread", "send", "--json", tid, "-")
	if err != nil {
		return fmt.Errorf("发送给 T3 Code 线程失败: %s (%v)", truncateLine(formatCmdErrDetail(out, errOut), 180), err)
	}
	// Atomically arm steerPending AFTER send succeeds so watchThread waits for the newly queued turn
	// even if Turn 1 finishes >18s later!
	s.mu.Lock()
	s.steerPending = true
	s.steerBaseRunCount = obsCount
	s.steerBaselineID = obsRunID
	s.steerGraceUntil = time.Now().Add(18 * time.Second)
	s.mu.Unlock()
	return nil
}

// resolveT3Project locates an existing project in T3 Code Desktop matching RepoPath/WorkDir,
// or registers one via `t3 project add` so the thread appears visibly inside the T3 Code desktop app.
// Detects offline T3 Code server immediately so we fail fast with an actionable message.
func resolveT3Project(ctx context.Context, t3Exe string, spec RunSpec) (projectArg string, displayName string, offlineErr error) {
	checkProject := func(p string) (matched bool, offline bool, errText string) {
		if strings.TrimSpace(p) == "" {
			return false, false, ""
		}
		cCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		out, errOut, err := runCmdSplitOutput(cCtx, "", "", t3Exe, "thread", "list", "--project", p, "--json")
		if err == nil {
			return true, false, ""
		}
		detail := formatCmdErrDetail(out, errOut)
		low := strings.ToLower(detail)
		if strings.Contains(low, "econnrefused") || strings.Contains(low, "not running") || strings.Contains(low, "failed to connect") || strings.Contains(low, "no running server") {
			return false, true, detail
		}
		return false, false, detail
	}

	if rp := strings.TrimSpace(spec.RepoPath); rp != "" {
		ok, off, txt := checkProject(rp)
		if off {
			return "", "", fmt.Errorf("T3 Code 桌面端未运行，请先打开 T3 Code 软件后再派发（%s）", truncateLine(txt, 140))
		}
		if ok {
			return rp, filepath.Base(rp), nil
		}
		aCtx, aCancel := context.WithTimeout(ctx, 8*time.Second)
		_, _, _ = runCmdSplitOutput(aCtx, "", "", t3Exe, "project", "add", rp)
		aCancel()
		return rp, filepath.Base(rp), nil
	}

	if wd := strings.TrimSpace(spec.WorkDir); wd != "" {
		ok, off, txt := checkProject(wd)
		if off {
			return "", "", fmt.Errorf("T3 Code 桌面端未运行，请先打开 T3 Code 软件后再派发（%s）", truncateLine(txt, 140))
		}
		if ok {
			return wd, filepath.Base(wd), nil
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		scratch := filepath.Join(home, ".t3", "scratch")
		ok, off, txt := checkProject(scratch)
		if off {
			return "", "", fmt.Errorf("T3 Code 桌面端未运行，请先打开 T3 Code 软件后再派发（%s）", truncateLine(txt, 140))
		}
		if ok {
			return scratch, "No project", nil
		}
	}
	if wd := strings.TrimSpace(spec.WorkDir); wd != "" {
		regDir := wd
		parent := filepath.Dir(filepath.Dir(wd))
		if strings.EqualFold(filepath.Base(parent), "tasks") {
			regDir = parent
		}
		aCtx, aCancel := context.WithTimeout(ctx, 8*time.Second)
		_, _, _ = runCmdSplitOutput(aCtx, "", "", t3Exe, "project", "add", "--title", "星舵任务", regDir)
		aCancel()
		return regDir, "星舵任务", nil
	}
	return ".", "默认项目", nil
}

func buildT3ThreadStartArgs(spec RunSpec, projectArg string) []string {
	custom := splitCustomArgs(spec.CustomArgs)
	hasFlag := func(flag string) bool {
		for _, a := range custom {
			if a == flag || strings.HasPrefix(a, flag+"=") {
				return true
			}
		}
		return false
	}
	// Minimal T3 invocation: message is fed purely over stdin (`-`), and T3 automatically derives the
	// thread title from the first line of the message unless an explicit distinct title is needed.
	args := []string{"thread", "start", "--json"}
	title := strings.TrimSpace(spec.TaskTitle)
	promptFirstLine := strings.TrimSpace(strings.SplitN(strings.TrimSpace(spec.Prompt), "\n", 2)[0])
	if title != "" && title != promptFirstLine && !hasFlag("--title") {
		args = append(args, "--title", truncateLine(title, 80))
	}
	if m := strings.TrimSpace(spec.Model); m != "" && !hasFlag("--model") {
		args = append(args, "--model", m)
		if ef := strings.TrimSpace(spec.Effort); ef != "" && hasFlag("--provider") && !hasFlag("--option") {
			args = append(args, "--option", "effort="+ef)
		}
	}
	if len(custom) > 0 {
		args = append(args, custom...)
	}
	args = append(args, projectArg, "-")
	return args
}

func isValidT3ThreadIDToken(s string) bool {
	if len(s) < 6 || strings.ContainsAny(s, " \t\r\n{}[]\"',;") {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == ':') {
			return false
		}
	}
	return true
}

func extractT3ThreadID(raw []byte) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return ""
	}
	jsonSlice := trimmed
	if idx := strings.Index(trimmed, "{"); idx > 0 {
		jsonSlice = trimmed[idx:]
	}
	var obj map[string]any
	if json.Unmarshal([]byte(jsonSlice), &obj) == nil {
		for _, k := range []string{"threadId", "id"} {
			if v, ok := obj[k].(string); ok && isValidT3ThreadIDToken(strings.TrimSpace(v)) {
				return strings.TrimSpace(v)
			}
		}
		if th, ok := obj["thread"].(map[string]any); ok {
			for _, k := range []string{"threadId", "id"} {
				if v, ok := th[k].(string); ok && isValidT3ThreadIDToken(strings.TrimSpace(v)) {
					return strings.TrimSpace(v)
				}
			}
		}
		return ""
	}
	for _, ln := range strings.Split(trimmed, "\n") {
		ln = strings.TrimSpace(ln)
		if isValidT3ThreadIDToken(ln) {
			return ln
		}
	}
	return ""
}

type t3ThreadSnapshot struct {
	RunCount    int
	LatestRunID string
	ActiveRunID string
	Status      string
}

func (s *t3Session) snapshotThreadState(ctx context.Context, threadID string) (t3ThreadSnapshot, error) {
	cCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	raw, errOut, err := runCmdSplitOutput(cCtx, "", "", s.spec.ExecutablePath, "thread", "show", threadID, "--messages", "1", "--json")
	if err != nil {
		return t3ThreadSnapshot{}, fmt.Errorf("%s (%v)", truncateLine(formatCmdErrDetail(raw, errOut), 160), err)
	}
	var resp struct {
		Thread struct {
			RunCount    int    `json:"runCount"`
			LatestRunID string `json:"latestRunId"`
			ActiveRunID string `json:"activeRunId"`
			Status      string `json:"status"`
		} `json:"thread"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return t3ThreadSnapshot{}, err
	}
	return t3ThreadSnapshot{
		RunCount:    resp.Thread.RunCount,
		LatestRunID: resp.Thread.LatestRunID,
		ActiveRunID: resp.Thread.ActiveRunID,
		Status:      resp.Thread.Status,
	}, nil
}

func (s *t3Session) inSteerGrace() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.steerGraceUntil.IsZero() && time.Now().Before(s.steerGraceUntil)
}

func (s *t3Session) consumeSteerPending() (bool, int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.steerPending {
		return false, 0, ""
	}
	s.steerPending = false
	return true, s.steerBaseRunCount, s.steerBaselineID
}

func (s *t3Session) run() {
	defer s.cancel()
	emitStep := func(kind, title string) {
		if s.isStopped() {
			return
		}
		s.emit(AgentEvent{Kind: EventStep, Step: &domain.StepEvent{
			TaskID: s.spec.TaskID, RunID: s.spec.RunID, Timestamp: time.Now().Local().Format("15:04:05"),
			Kind: kind, Title: title, CreatedAt: time.Now().UTC(),
		}})
	}

	if existingTID := strings.TrimSpace(s.spec.ResumeSessionID); existingTID != "" {
		s.mu.Lock()
		s.sessionID = existingTID
		s.mu.Unlock()
		emitStep("OUT", "已重连 T3 Code 桌面端线程："+existingTID)
		baseSnap, snapErr := s.snapshotThreadState(s.ctx, existingTID)
		if snapErr != nil && !s.isStopped() {
			baseSnap, snapErr = s.snapshotThreadState(s.ctx, existingTID)
		}
		if snapErr != nil {
			if !s.isStopped() {
				s.emit(AgentEvent{Kind: EventFailed, Error: "无法读取 T3 Code 原线程基线状态（请确认 T3 Code 已运行）：" + snapErr.Error()})
			}
			return
		}
		s.mu.Lock()
		s.lastObservedRunCount = baseSnap.RunCount
		s.lastObservedRunID = baseSnap.LatestRunID
		s.mu.Unlock()

		rp := strings.TrimSpace(s.spec.ResumePrompt)
		reattachNoPrompt := rp == ""
		if rp != "" {
			sendCtx, sendCancel := context.WithTimeout(s.ctx, 20*time.Second)
			if err := s.SendInput(sendCtx, rp); err != nil {
				sendCancel()
				if !s.isStopped() {
					s.emit(AgentEvent{Kind: EventFailed, Error: err.Error()})
				}
				return
			}
			sendCancel()
			// Reset steerPending since baseSnap already holds the pre-send baseline!
			s.mu.Lock()
			s.steerPending = false
			s.mu.Unlock()
		}
		s.watchThread(existingTID, baseSnap, reattachNoPrompt, emitStep)
		return
	}

	emitStep("TOOL", "T3 Code · 定位桌面端项目并创建可见线程")
	lCtx, lCancel := context.WithTimeout(s.ctx, 35*time.Second)
	defer lCancel()
	s.mu.Lock()
	spec := s.spec
	s.mu.Unlock()
	if s.isStopped() {
		return
	}

	projectArg, displayProj, offErr := resolveT3Project(lCtx, spec.ExecutablePath, spec)
	if offErr != nil {
		if !s.isStopped() {
			s.emit(AgentEvent{Kind: EventFailed, Error: offErr.Error()})
		}
		return
	}
	if s.isStopped() {
		return
	}

	launchThread := func(curSpec RunSpec) (stdout, stderr []byte, err error) {
		args := buildT3ThreadStartArgs(curSpec, projectArg)
		cmd := exec.CommandContext(lCtx, curSpec.ExecutablePath, args...)
		if curSpec.WorkDir != "" {
			cmd.Dir = curSpec.WorkDir
		}
		cmd.Stdin = strings.NewReader(curSpec.Prompt)
		outBuf := &limitedBuffer{max: 512 * 1024}
		errBuf := &limitedBuffer{max: 128 * 1024}
		cmd.Stdout = outBuf
		cmd.Stderr = errBuf
		configureCmdLifecycle(cmd)
		if err := cmd.Start(); err != nil {
			return nil, nil, err
		}
		s.mu.Lock()
		if s.aborted || s.detached {
			s.mu.Unlock()
			if cmd.Process != nil {
				_ = killProcessTree(cmd.Process.Pid)
			}
			_ = cmd.Wait()
			return nil, nil, errors.New("aborted")
		}
		s.cmd = cmd
		s.mu.Unlock()
		err = cmd.Wait()
		s.mu.Lock()
		s.cmd = nil
		s.mu.Unlock()
		return outBuf.Bytes(), errBuf.Bytes(), err
	}

	outBytes, errBytes, err := launchThread(spec)
	if err != nil && !s.isStopped() && strings.TrimSpace(spec.Model) != "" {
		low := strings.ToLower(formatCmdErrDetail(outBytes, errBytes))
		if strings.Contains(low, "model") || strings.Contains(low, "provider") || strings.Contains(low, "unknown") {
			emitStep("SYSTEM", fmt.Sprintf("T3 Code 不识别模型 %q，已自动回退使用项目默认模型启动", spec.Model))
			fallbackSpec := spec
			fallbackSpec.Model = ""
			fallbackSpec.Effort = ""
			outBytes, errBytes, err = launchThread(fallbackSpec)
		}
	}

	if s.isStopped() {
		return
	}
	if err != nil {
		msg := formatCmdErrDetail(outBytes, errBytes)
		if strings.Contains(strings.ToLower(msg), "connect") || strings.Contains(strings.ToLower(msg), "not running") || strings.Contains(strings.ToLower(msg), "econnrefused") {
			s.emit(AgentEvent{Kind: EventFailed, Error: fmt.Sprintf("未连接到 T3 Code 桌面端服务（请确认 T3 Code 已打开运行）：%s", truncateLine(msg, 180))})
			return
		}
		s.emit(AgentEvent{Kind: EventFailed, Error: fmt.Sprintf("T3 Code 创建线程失败: %s (%v)", truncateLine(msg, 220), err)})
		return
	}

	tid := extractT3ThreadID(outBytes)
	if tid == "" {
		s.emit(AgentEvent{Kind: EventFailed, Error: "T3 Code 未返回有效 threadId：" + truncateLine(formatCmdErrDetail(outBytes, errBytes), 180)})
		return
	}
	s.mu.Lock()
	if s.aborted || s.detached {
		s.mu.Unlock()
		return
	}
	s.sessionID = tid
	s.mu.Unlock()
	// Persist the resolved T3 project path as WorkspacePath for non-code tasks so `t3 app <WorkspacePath>` always opens the exact project!
	resolvedWS := ""
	if strings.TrimSpace(spec.RepoPath) == "" && filepath.IsAbs(projectArg) {
		resolvedWS = projectArg
	}
	s.emit(AgentEvent{Kind: EventSessionID, SessionID: tid, WorkspacePath: resolvedWS})
	emitStep("OUT", fmt.Sprintf("T3 Code 桌面端已创建可见线程（项目：%s · 线程：%s），可随时切到 T3 Code 继续对话", displayProj, tid))
	s.watchThread(tid, t3ThreadSnapshot{}, false, emitStep)
}

func (s *t3Session) watchThread(threadID string, baseline t3ThreadSnapshot, reattachNoPrompt bool, emitStep func(string, string)) {
	var lastMsgText string
	var lastPendingRun string
	consecErrs := 0
	sawNewRun := false
	idleTicks := 0
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		}
		if s.isStopped() {
			return
		}
		// Atomically advance baseline when user sent a live steer so Turn 1 finishing later cannot falsely complete Turn 2!
		if steered, baseCnt, baseID := s.consumeSteerPending(); steered {
			baseline.RunCount = baseCnt
			baseline.LatestRunID = baseID
			sawNewRun = false
			idleTicks = 0
			lastMsgText = ""
			reattachNoPrompt = false
		}
		ctx, cancel := context.WithTimeout(s.ctx, 8*time.Second)
		raw, errOut, err := runCmdSplitOutput(ctx, "", "", s.spec.ExecutablePath, "thread", "show", threadID, "--messages", "6", "--json")
		cancel()

		if s.isStopped() {
			return
		}
		if err != nil {
			consecErrs++
			if consecErrs >= 4 {
				s.emit(AgentEvent{Kind: EventFailed, Error: "T3 Code 线程状态读取连续失败：" + truncateLine(formatCmdErrDetail(raw, errOut), 180)})
				return
			}
			continue
		}

		var resp struct {
			Thread struct {
				Status              string `json:"status"`
				RunCount            int    `json:"runCount"`
				LatestRunID         string `json:"latestRunId"`
				ActiveRunID         string `json:"activeRunId"`
				PendingRequestCount int    `json:"pendingRequestCount"`
			} `json:"thread"`
			Messages []struct {
				Role  string `json:"role"`
				RunID string `json:"runId"`
				Text  string `json:"text"`
			} `json:"messages"`
		}
		if json.Unmarshal(raw, &resp) != nil {
			consecErrs++
			if consecErrs >= 4 {
				s.emit(AgentEvent{Kind: EventFailed, Error: "T3 Code 线程状态返回格式异常：" + truncateLine(string(raw), 160)})
				return
			}
			continue
		}
		consecErrs = 0

		s.mu.Lock()
		s.lastObservedRunCount = resp.Thread.RunCount
		s.lastObservedRunID = resp.Thread.LatestRunID
		s.mu.Unlock()

		if resp.Thread.ActiveRunID != "" ||
			resp.Thread.RunCount > baseline.RunCount ||
			(resp.Thread.LatestRunID != "" && resp.Thread.LatestRunID != baseline.LatestRunID) {
			sawNewRun = true
		}
		if resp.Thread.ActiveRunID != "" {
			s.emit(AgentEvent{Kind: EventHeartbeat})
		}

		latestAssistant := ""
		for i := len(resp.Messages) - 1; i >= 0; i-- {
			m := resp.Messages[i]
			if !strings.EqualFold(m.Role, "assistant") || strings.TrimSpace(m.Text) == "" {
				continue
			}
			if !reattachNoPrompt && baseline.LatestRunID != "" && m.RunID == baseline.LatestRunID {
				continue
			}
			latestAssistant = strings.TrimSpace(m.Text)
			break
		}
		if latestAssistant != "" && latestAssistant != lastMsgText {
			lastMsgText = latestAssistant
			emitStep("OUT", truncateLine(latestAssistant, 320))
		}

		if resp.Thread.PendingRequestCount > 0 {
			sawNewRun = true
			idleTicks = 0
			key := resp.Thread.LatestRunID
			if key == "" {
				key = "pending"
			}
			if key != lastPendingRun {
				lastPendingRun = key
				s.emit(AgentEvent{
					Kind: EventCheckpoint,
					Checkpoint: &domain.Checkpoint{
						ID:        "cp_" + uuid.NewString()[:8],
						TaskID:    s.spec.TaskID,
						RunID:     s.spec.RunID,
						Kind:      "question",
						Title:     "T3 Code 线程等待你回复",
						Prompt:    "T3 Code 桌面端线程正在等待你的确认或补充信息，可在下方直接回复，或点击「在 T3 Code 桌面端打开」继续对话。",
						CreatedAt: time.Now().UTC(),
					},
				})
			}
			continue
		}
		if lastPendingRun != "" {
			lastPendingRun = ""
			s.emit(AgentEvent{Kind: EventCheckpointCleared})
		}

		st := strings.ToLower(strings.TrimSpace(resp.Thread.Status))
		if sawNewRun && !s.inSteerGrace() && (st == "failed" || st == "error" || st == "cancelled") {
			errSummary := truncateLine(latestAssistant, 220)
			if errSummary == "" {
				errSummary = "T3 Code 线程执行未完成（status=" + resp.Thread.Status + "）"
			}
			s.emit(AgentEvent{Kind: EventFailed, Error: errSummary})
			return
		}
		completedReady := (sawNewRun || (reattachNoPrompt && resp.Thread.RunCount > 0)) && resp.Thread.ActiveRunID == "" && (st == "completed" || st == "done" || st == "idle")
		if completedReady {
			if s.inSteerGrace() {
				idleTicks = 0
				continue
			}
			idleTicks++
			if (latestAssistant != "" && !reattachNoPrompt) || idleTicks >= 2 {
				sum := truncateLine(latestAssistant, 400)
				if sum == "" {
					sum = "T3 Code 桌面端线程本轮已完成，你可以直接在 T3 Code 继续对话或在星舵验收。"
				}
				s.emit(AgentEvent{Kind: EventCompleted, Summary: sum})
				return
			}
		} else {
			idleTicks = 0
		}
	}
}

// InspectDesktopSession performs a one-shot live read of an Orca or T3 Code desktop session
// so StarHelm can pull new replies/status when the user continues chatting inside the desktop app.
func InspectDesktopSession(ctx context.Context, stationID domain.StationID, exePath, sessionID string) (DesktopSessionInfo, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return DesktopSessionInfo{}, errors.New("当前任务尚无已关联的桌面端会话 ID")
	}
	switch stationID {
	case domain.StationT3Code:
		t3CLI := resolveT3CLIPath(exePath)
		if t3CLI == "" {
			return DesktopSessionInfo{}, errors.New("未找到官方 t3 CLI")
		}
		cCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		raw, errOut, err := runCmdSplitOutput(cCtx, "", "", t3CLI, "thread", "show", sid, "--messages", "8", "--json")
		if err != nil {
			return DesktopSessionInfo{}, fmt.Errorf("读取 T3 Code 线程失败：%s", truncateLine(formatCmdErrDetail(raw, errOut), 180))
		}
		var resp struct {
			Thread struct {
				Status              string `json:"status"`
				ActiveRunID         string `json:"activeRunId"`
				PendingRequestCount int    `json:"pendingRequestCount"`
				WorktreePath        string `json:"worktreePath"`
			} `json:"thread"`
			Messages []struct {
				Role string `json:"role"`
				Text string `json:"text"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return DesktopSessionInfo{}, fmt.Errorf("解析 T3 Code 线程输出失败：%v", err)
		}
		latest := ""
		for i := len(resp.Messages) - 1; i >= 0; i-- {
			if strings.EqualFold(resp.Messages[i].Role, "assistant") && strings.TrimSpace(resp.Messages[i].Text) != "" {
				latest = strings.TrimSpace(resp.Messages[i].Text)
				break
			}
		}
		st := "done"
		lowSt := strings.ToLower(strings.TrimSpace(resp.Thread.Status))
		if resp.Thread.PendingRequestCount > 0 {
			st = "waiting"
		} else if resp.Thread.ActiveRunID != "" || lowSt == "running" || lowSt == "working" {
			st = "working"
		} else if lowSt == "failed" || lowSt == "error" {
			st = "failed"
		}
		return DesktopSessionInfo{
			Found:         true,
			State:         st,
			LatestMessage: latest,
			WorkspacePath: resp.Thread.WorktreePath,
		}, nil

	case domain.StationOrca:
		info := orcaLaunchInfo{}
		if strings.HasPrefix(sid, "orca_session_id:") {
			info.OrcaSessionID = strings.TrimPrefix(sid, "orca_session_id:")
		} else {
			info.TerminalHandle = sid
			pk, wtID := resolveOrcaTerminalMeta(ctx, exePath, sid)
			info.PaneKey = pk
			info.WorktreeID = wtID
		}
		st := queryOrcaAgentStateOnce(ctx, exePath, info)
		latest := st.LastAssistantMessage
		if latest == "" && info.TerminalHandle != "" {
			rCtx, rCancel := context.WithTimeout(ctx, 5*time.Second)
			raw, _, err := runCmdSplitOutput(rCtx, "", "", exePath, "terminal", "read", "--terminal", info.TerminalHandle, "--screen", "--json")
			rCancel()
			if err == nil {
				var tResp struct {
					Result struct {
						Terminal struct {
							Tail []string `json:"tail"`
						} `json:"terminal"`
					} `json:"result"`
				}
				if json.Unmarshal(raw, &tResp) == nil && len(tResp.Result.Terminal.Tail) > 0 {
					latest = cleanOrcaTerminalTail(tResp.Result.Terminal.Tail, 4)
				}
			}
		}
		normSt := "done"
		switch st.State {
		case "working", "running":
			normSt = "working"
		case "waiting", "needs_input", "approval":
			normSt = "waiting"
		}
		return DesktopSessionInfo{
			Found:         st.Found || latest != "",
			State:         normSt,
			LatestMessage: latest,
		}, nil

	default:
		return DesktopSessionInfo{}, fmt.Errorf("工位 %s 不支持桌面端状态同步", stationID)
	}
}

// OpenInDesktopApp switches Orca Desktop or T3 Code Desktop directly to the task's live session/workspace.
// Uses independent timeouts for wake vs focus so waking a cold desktop app never starves the switch call.
func OpenInDesktopApp(ctx context.Context, stationID domain.StationID, exePath, sessionID, repoPath, workDir string) error {
	switch stationID {
	case domain.StationOrca:
		wakeCtx, wakeCancel := context.WithTimeout(ctx, 10*time.Second)
		ensureOrcaRunning(wakeCtx, exePath)
		wakeCancel()
		if sid := strings.TrimSpace(sessionID); sid != "" && !strings.HasPrefix(sid, "orca_session_id:") {
			swCtx, swCancel := context.WithTimeout(ctx, 6*time.Second)
			_, _, err := runCmdSplitOutput(swCtx, "", "", exePath, "terminal", "switch", "--terminal", sid)
			swCancel()
			if err == nil {
				return nil
			}
		}
		opCtx, opCancel := context.WithTimeout(ctx, 6*time.Second)
		_, _, err := runCmdSplitOutput(opCtx, "", "", exePath, "open")
		opCancel()
		return err
	case domain.StationT3Code:
		t3CLI := resolveT3CLIPath(exePath)
		if t3CLI == "" {
			return errors.New("未找到官方 t3 CLI（~/.t3/bin/t3.cmd）")
		}
		targetDir := strings.TrimSpace(repoPath)
		if targetDir == "" {
			targetDir = strings.TrimSpace(workDir)
		}
		args := []string{"app"}
		if targetDir != "" {
			args = append(args, targetDir)
		}
		opCtx, opCancel := context.WithTimeout(ctx, 10*time.Second)
		_, _, err := runCmdSplitOutput(opCtx, "", "", t3CLI, args...)
		opCancel()
		return err
	default:
		return fmt.Errorf("工位 %s 无独立桌面客户端窗口", stationID)
	}
}

// cleanOrcaTerminalTail filters out TUI separator bars, Powerline statusline glyphs, and footer hints
// so StarHelm's step stream & desktop sync preview show actual agent output rather than TUI chrome.
func cleanOrcaTerminalTail(lines []string, maxLines int) string {
	if len(lines) == 0 || maxLines <= 0 {
		return ""
	}
	isNoise := func(s string) bool {
		if s == "" {
			return true
		}
		// Powerline status bar / prompt chrome glyphs
		if strings.ContainsAny(s, "\ue0b0\ue0b2\ue0b4\ue0b6") {
			return true
		}
		low := strings.ToLower(s)
		if strings.Contains(low, "press up to edit") || strings.Contains(low, "shift+tab") || strings.Contains(low, "esc to interrupt") || strings.Contains(s, "剩余 │") || strings.Contains(s, "重置:") {
			return true
		}
		// Pure horizontal rule / separator lines (─ ━ ═ - _ =)
		nonRule := 0
		for _, r := range s {
			if r != '─' && r != '━' && r != '═' && r != '-' && r != '=' && r != '_' && r != ' ' && r != '\t' && r != '│' && r != '╭' && r != '╮' && r != '╰' && r != '╯' {
				nonRule++
				break
			}
		}
		return nonRule == 0
	}
	var cleaned []string
	for _, ln := range lines {
		s := strings.Join(strings.Fields(ln), " ")
		if isNoise(s) {
			continue
		}
		cleaned = append(cleaned, s)
	}
	if len(cleaned) == 0 {
		return ""
	}
	if len(cleaned) > maxLines {
		cleaned = cleaned[len(cleaned)-maxLines:]
	}
	return truncateLine(strings.Join(cleaned, " | "), 280)
}

func truncateLine(s string, max int) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "..."
}
