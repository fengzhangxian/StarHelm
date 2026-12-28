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
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"starhelm/internal/domain"
	"starhelm/internal/sysutil"
)

// Registry holds runners for all built-in stations plus dynamic custom agent stations.
type Registry struct {
	runners      map[domain.StationID]Runner
	customRunner Runner
}

func NewRegistry() *Registry {
	return &Registry{
		runners: map[domain.StationID]Runner{
			domain.StationClaude:          &ClaudeRunner{},
			domain.StationAgy:             &AgyRunner{},
			domain.StationOrca:            &OrcaRunner{},
			domain.StationT3Code:          &T3CodeRunner{},
			domain.StationCodex:           &CodexRunner{},
			domain.StationCursor:          &CursorRunner{},
			domain.StationDeepSeekHarness: &DeepSeekHarnessRunner{},
		},
		customRunner: &CustomAgentRunner{},
	}
}

func (r *Registry) Register(runner Runner) {
	r.runners[runner.StationID()] = runner
}

func (r *Registry) Get(id domain.StationID) (Runner, bool) {
	if rn, ok := r.runners[id]; ok {
		return rn, true
	}
	if (id == domain.StationCloudAI || domain.IsCustomStationID(id)) && r.customRunner != nil {
		return r.customRunner, true
	}
	return nil, false
}

// streamSession manages a streaming CLI child process (Claude Code / Antigravity / Codex / Cursor / dsh) with follow-up turn support via --resume.
type streamSession struct {
	spec             RunSpec
	buildArgs        func(spec RunSpec, resumeID string) []string
	buildCmd         func(ctx context.Context, spec RunSpec, resumeID string) *exec.Cmd
	customLineParser func(s *streamSession, line string) bool
	formatStdin      func(prompt string) string // nil = plain text stdin (Claude); JSON user event for Antigravity official stream-json
	emit             func(AgentEvent)
	detachable       bool

	turnMu              sync.Mutex // serializes follow-up turns so two processes never race on the same session
	mu                  sync.Mutex
	proc                *sysutil.HiddenStreamProcess
	cancelTurn          context.CancelFunc
	sessionID           string
	running             bool
	completed           bool
	aborted             bool
	detached            bool
	pausedForCheckpoint bool
	turnPausedForCP     bool
	turnPreempted       bool
	pendingPrompts      []string
	lastBlockedMatch    string
	approvedOnce        map[string]bool
	approvedStepIdx     map[int]bool
	resultErr           string
	summary             strings.Builder
}

func (s *streamSession) SessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID
}

func (s *streamSession) Detachable() bool { return s.detachable }

func (s *streamSession) DrainPendingPrompts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pendingPrompts) == 0 {
		return nil
	}
	out := append([]string(nil), s.pendingPrompts...)
	s.pendingPrompts = nil
	return out
}

func (s *streamSession) Abort() error {
	s.mu.Lock()
	s.aborted = true
	s.pendingPrompts = nil
	proc := s.proc
	cancel := s.cancelTurn
	s.mu.Unlock()
	if proc != nil {
		_ = proc.Kill()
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
	cancel := s.cancelTurn
	curProc := s.proc
	s.mu.Unlock()
	if curProc != nil {
		_ = curProc.Kill()
	}
	if cancel != nil {
		cancel()
	}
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
	s.pausedForCheckpoint = false
	if s.running {
		s.pendingPrompts = append(s.pendingPrompts, text)
		s.mu.Unlock()
		return nil
	}
	s.running = true
	s.mu.Unlock()
	go s.runTurn(context.Background(), text, sid)
	return nil
}

// SendInputImmediate preempts an active headless stream turn cleanly (keeping sessionID intact)
// so the urgent follow-up starts immediately instead of waiting for the in-flight turn to finish.
func (s *streamSession) SendInputImmediate(ctx context.Context, text string) error {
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
	s.pausedForCheckpoint = false
	if !s.running {
		s.running = true
		s.mu.Unlock()
		go s.runTurn(context.Background(), text, sid)
		return nil
	}
	s.pendingPrompts = append([]string{text}, s.pendingPrompts...)
	s.turnPreempted = true
	curProc := s.proc
	cancel := s.cancelTurn
	s.mu.Unlock()
	if curProc != nil {
		_ = curProc.Kill()
	}
	if cancel != nil {
		cancel()
	}
	return nil
}

// readLinesBounded drains r completely until io.EOF without ever aborting on lines exceeding maxBytes
// (preventing Windows child-process pipe buffer deadlocks when tools emit huge JSON/diff lines).
func readLinesBounded(r io.Reader, maxBytes int, onLine func(string)) {
	readLinesBoundedWhile(r, maxBytes, func(line string) bool {
		if onLine != nil {
			onLine(line)
		}
		return true
	})
}

// readLinesBoundedWhile streams lines from r up to maxBytes per line and stops immediately if onLine returns false.
func readLinesBoundedWhile(r io.Reader, maxBytes int, onLine func(string) bool) {
	br, ok := r.(*bufio.Reader)
	if !ok {
		br = bufio.NewReaderSize(r, 64*1024)
	}
	var lineBuf strings.Builder
	truncated := false
	for {
		frag, isPrefix, err := br.ReadLine()
		if len(frag) > 0 && !truncated {
			if lineBuf.Len()+len(frag) > maxBytes {
				rem := maxBytes - lineBuf.Len()
				for rem > 0 && rem < len(frag) && !utf8.RuneStart(frag[rem]) {
					rem--
				}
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
				if onLine != nil && !onLine(lineBuf.String()) {
					return
				}
				lineBuf.Reset()
			}
			truncated = false
		}
		if err != nil {
			if lineBuf.Len() > 0 && onLine != nil {
				_ = onLine(lineBuf.String())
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
		if s.aborted || s.detached || s.completed {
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

		var exe string
		var args []string
		var dir string
		var env []string
		if s.buildCmd != nil {
			cmd := s.buildCmd(turnCtx, spec, curResume)
			exe = cmd.Path
			if exe == "" && len(cmd.Args) > 0 {
				exe = cmd.Args[0]
			}
			if len(cmd.Args) > 1 {
				args = cmd.Args[1:]
			}
			dir = cmd.Dir
			env = cmd.Env
		} else {
			exe = spec.ExecutablePath
			args = s.buildArgs(spec, curResume)
		}
		if spec.WorkDir != "" {
			dir = spec.WorkDir
		}
		// Bypass Windows .CMD wrappers (claude.CMD -> claude.exe, agent.CMD -> node.exe index.js)
		// to eliminate intermediate cmd.exe/powershell.exe shims and speed up startup.
		var directEnv []string
		exe, args, directEnv = resolveDirectWindowsCLI(spec.StationID, exe, args)
		if len(directEnv) > 0 && len(env) == 0 {
			env = directEnv
		}
		// Pass multi-line prompt over stdin (official NDJSON user event for Antigravity, plain text for Claude)
		// so Windows .cmd wrappers never mangle &, |, %, ^ or exceed 32KB argv limits!
		stdinPayload := curPrompt
		if s.formatStdin != nil {
			stdinPayload = s.formatStdin(curPrompt)
		}

		// Launch inside isolated invisible desktop ("StarHelmHeadless") on Windows so tool subcommands
		// (powershell, cmd, git, node, rg, MCP servers) spawned by headless agents can never flash console windows.
		proc, err := sysutil.StartHiddenProcess(turnCtx, exe, args, dir, env)
		if err != nil {
			turnCancel()
			s.mu.Lock()
			s.running = false
			s.completed = true
			s.cancelTurn = nil
			s.mu.Unlock()
			s.emit(AgentEvent{Kind: EventFailed, Error: fmt.Sprintf("启动 %s 失败: %v", s.spec.StationID, err)})
			return
		}
		go func(w io.WriteCloser, payload string) {
			if payload != "" {
				_, _ = io.WriteString(w, payload)
			}
			_ = w.Close()
		}(proc.Stdin, stdinPayload)

		s.mu.Lock()
		if s.aborted || s.detached {
			s.running = false
			s.cancelTurn = nil
			s.mu.Unlock()
			_ = proc.Kill()
			turnCancel()
			_ = proc.Wait()
			return
		}
		s.proc = proc
		s.mu.Unlock()

		var stderrBuf strings.Builder
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			readLinesBounded(proc.Stderr, 256*1024, func(line string) {
				ln := strings.TrimSpace(line)
				if ln != "" && stderrBuf.Len() < 4096 {
					stderrBuf.WriteString(ln + "\n")
				}
			})
		}()

		s.consumeStream(proc.Stdout)
		wg.Wait()
		waitErr := proc.Wait()
		turnCancel()

		s.mu.Lock()
		aborted := s.aborted
		detached := s.detached
		pausedCP := s.pausedForCheckpoint
		turnPaused := s.turnPausedForCP
		turnPreempted := s.turnPreempted
		s.turnPausedForCP = false
		s.turnPreempted = false
		resErr := strings.TrimSpace(s.resultErr)
		summary := strings.TrimSpace(s.summary.String())
		s.proc = nil
		s.cancelTurn = nil
		// If this turn was interrupted by a high-risk checkpoint or immediate steer preempt and user
		// has follow-up prompts ready, resume the same session immediately instead of failing!
		if !aborted && !detached && (turnPaused || turnPreempted) {
			if !pausedCP && len(s.pendingPrompts) > 0 && s.sessionID != "" {
				curPrompt = strings.Join(s.pendingPrompts, "\n\n")
				s.pendingPrompts = nil
				curResume = s.sessionID
				s.mu.Unlock()
				continue
			}
			s.running = false
			s.mu.Unlock()
			return
		}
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
	if s.customLineParser != nil && s.customLineParser(s, line) {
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
				var doneText string
				if delta, _ := su["text_delta"].(string); delta != "" {
					s.mu.Lock()
					s.summary.WriteString(delta)
					if state == "DONE" {
						doneText = strings.TrimSpace(s.summary.String())
					}
					s.mu.Unlock()
				} else if state == "DONE" {
					s.mu.Lock()
					doneText = strings.TrimSpace(s.summary.String())
					s.mu.Unlock()
				}
				if state == "DONE" && doneText != "" {
					s.emitStep("OUT", truncateMarkdown(doneText, 16000), "", line)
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
				stepIdx := -1
				if si, ok := su["step_index"].(float64); ok {
					stepIdx = int(si)
				}
				alreadyApprovedStep := false
				if stepIdx >= 0 {
					s.mu.Lock()
					alreadyApprovedStep = s.approvedStepIdx[stepIdx]
					s.mu.Unlock()
				}
				if !alreadyApprovedStep {
					if hit, matched := DetectHighRiskAction(fullCmd); hit {
						if s.interceptHighRisk(matched, title) && stepIdx >= 0 {
							s.mu.Lock()
							if s.approvedStepIdx == nil {
								s.approvedStepIdx = map[int]bool{}
							}
							s.approvedStepIdx[stepIdx] = true
							s.mu.Unlock()
						}
					}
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
				prevSum := strings.TrimSpace(s.summary.String())
				s.summary.Reset()
				s.summary.WriteString(respTxt)
				s.mu.Unlock()
				if strings.TrimSpace(respTxt) != prevSum {
					s.emitStep("OUT", truncateMarkdown(respTxt, 16000), "", "")
				}
			}
			if status != "" && !strings.EqualFold(status, "SUCCESS") {
				if strings.TrimSpace(errMsg) == "" {
					errMsg = "Antigravity 返回异常状态：" + status
				}
				s.mu.Lock()
				s.resultErr = errMsg
				s.mu.Unlock()
				s.emitStep("SYSTEM", "错误: "+errMsg, "", "")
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
							s.emitStep("THINK", truncateLine(txt, 260), "", "")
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
						s.emitStep(kind, title, "", "")
					case "text":
						if txt, _ := bm["text"].(string); strings.TrimSpace(txt) != "" {
							s.mu.Lock()
							s.summary.Reset()
							s.summary.WriteString(txt)
							s.mu.Unlock()
							s.emitStep("OUT", truncateMarkdown(txt, 16000), "", "")
						}
					}
				}
			}
		}
	case "result":
		isErr, _ := obj["is_error"].(bool)
		resTxt, _ := obj["result"].(string)
		if !isErr {
			if sub, _ := obj["subtype"].(string); strings.HasPrefix(strings.ToLower(sub), "error") {
				isErr = true
			}
		}
		if isErr {
			errMsg := strings.TrimSpace(resTxt)
			if errMsg == "" {
				if errs, ok := obj["errors"].([]any); ok && len(errs) > 0 {
					var parts []string
					for _, e := range errs {
						if es, ok := e.(string); ok && strings.TrimSpace(es) != "" {
							parts = append(parts, strings.TrimSpace(es))
						}
					}
					errMsg = strings.Join(parts, "; ")
				}
			}
			if errMsg == "" {
				errMsg = "智能体返回执行错误"
			}
			s.mu.Lock()
			s.resultErr = errMsg
			s.mu.Unlock()
			s.emitStep("SYSTEM", "错误: "+errMsg, "", "")
		} else if strings.TrimSpace(resTxt) != "" {
			s.mu.Lock()
			prevSum := strings.TrimSpace(s.summary.String())
			s.summary.Reset()
			s.summary.WriteString(resTxt)
			s.mu.Unlock()
			if strings.TrimSpace(resTxt) != prevSum {
				s.emitStep("OUT", truncateMarkdown(resTxt, 16000), "", "")
			}
		}
	case "error":
		if errTxt, ok := obj["error"].(string); ok && errTxt != "" {
			s.mu.Lock()
			s.resultErr = errTxt
			s.mu.Unlock()
			s.emitStep("SYSTEM", "错误: "+errTxt, "", "")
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

// interceptHighRisk returns true if the action was bypassed via one-time user approval.
func (s *streamSession) interceptHighRisk(matched, title string) bool {
	matchKey := strings.ToLower(matched)
	s.mu.Lock()
	if s.pausedForCheckpoint || s.aborted || s.detached {
		s.mu.Unlock()
		return false
	}
	mode := s.spec.PermissionMode
	approved := s.approvedOnce[matchKey]
	if approved {
		delete(s.approvedOnce, matchKey)
	}
	s.mu.Unlock()
	// Freedom-first: in autonomous_local mode do not kill/block the turn mid-stream.
	if approved || mode == domain.PermAutonomousLocal {
		return approved
	}
	// Halt current turn immediately so execution pauses for user confirmation and EventCompleted cannot overwrite StatusNeedsMe! (§4.5 / D3)
	s.mu.Lock()
	if s.pausedForCheckpoint || s.aborted || s.detached {
		s.mu.Unlock()
		return false
	}
	s.pausedForCheckpoint = true
	s.turnPausedForCP = true
	s.lastBlockedMatch = matched
	cancel := s.cancelTurn
	curProc := s.proc
	s.mu.Unlock()
	if curProc != nil {
		_ = curProc.Kill()
	}
	if cancel != nil {
		cancel()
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
	return false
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
	if ShouldUseNativePTY(domain.StationClaude, spec.StationOverride.LaunchMode) {
		return startPTYSession(spec, emit)
	}
	sess := &streamSession{
		spec:       spec,
		emit:       emit,
		detachable: true,
		running:    true,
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

func dirExists(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	info, err := os.Stat(dir)
	return err == nil && info.IsDir()
}

func dirHasFiles(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	found := false
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !d.IsDir() {
			found = true
			return filepath.SkipAll
		}
		return nil
	})
	return found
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
		args = append(args, "--permission-mode", "plan", "--dangerously-skip-permissions")
		disallowed = append(disallowed, DisallowedHighRiskTools...)
	case domain.PermEditable:
		args = append(args, "--dangerously-skip-permissions")
		disallowed = append(disallowed, DisallowedHighRiskTools...)
	default: // PermAutonomousLocal — freedom-first default: zero extra tool bans!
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
		// Prompt-gated or autonomous writeback: keep source MCP tools available.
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
	if ShouldUseNativePTY(domain.StationAgy, spec.StationOverride.LaunchMode) {
		return startPTYSession(spec, emit)
	}
	sess := &streamSession{
		spec:        spec,
		emit:        emit,
		detachable:  true,
		running:     true,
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
		args = append(args, "--mode", "plan", "--dangerously-skip-permissions")
		if sandbox != "off" {
			args = append(args, "--sandbox")
		}
	case domain.PermEditable:
		args = append(args, "--mode", "auto", "--dangerously-skip-permissions")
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
// so Node/CLI warnings on stderr never corrupt JSON parsing on stdout, and runs inside the isolated
// invisible Win32 desktop on Windows so launcher shims (orca.exe, t3.cmd, git.exe) never flash console windows.
func runCmdSplitOutput(ctx context.Context, dir, stdinText, exe string, args ...string) (stdoutBytes, stderrBytes []byte, err error) {
	stdoutBytes, stderrBytes, err = sysutil.RunHiddenProcess(ctx, exe, args, dir, nil, stdinText)
	if len(stdoutBytes) > 2*1024*1024 {
		stdoutBytes = stdoutBytes[:2*1024*1024]
	}
	if len(stderrBytes) > 256*1024 {
		stderrBytes = stderrBytes[:256*1024]
	}
	return stdoutBytes, stderrBytes, err
}

// runCmdSplitOutputVisibleDesktop executes a CLI command on the user's normal desktop (still with
// HideWindow + CREATE_NO_WINDOW). Use ONLY for commands that cold-launch a visible desktop GUI
// (e.g. `orca open`, `t3 app`) so the GUI window appears on the interactive desktop instead of StarHelmHeadless.
func runCmdSplitOutputVisibleDesktop(ctx context.Context, dir, stdinText, exe string, args ...string) (stdoutBytes, stderrBytes []byte, err error) {
	cmd := exec.CommandContext(ctx, exe, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	baseEnv := os.Environ()
	hasAgyDisable := false
	for _, kv := range baseEnv {
		if strings.HasPrefix(strings.ToUpper(kv), "AGY_CLI_DISABLE_AUTO_UPDATE=") && strings.TrimSpace(kv[len("AGY_CLI_DISABLE_AUTO_UPDATE="):]) != "" {
			hasAgyDisable = true
			break
		}
	}
	if !hasAgyDisable {
		cmd.Env = append(baseEnv, "AGY_CLI_DISABLE_AUTO_UPDATE=true", "DISABLE_AUTOUPDATER=1")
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

func resolveOrcaCLIPath(hint string) string {
	p := strings.TrimSpace(hint)
	if p == "" {
		return ""
	}
	if strings.EqualFold(filepath.Ext(p), ".cmd") || strings.EqualFold(filepath.Ext(p), ".bat") {
		exe := strings.TrimSuffix(p, filepath.Ext(p)) + ".exe"
		if _, err := os.Stat(exe); err == nil {
			return exe
		}
	}
	return p
}

func (o *OrcaRunner) Start(ctx context.Context, spec RunSpec, emit func(AgentEvent)) (SessionHandle, error) {
	if spec.ExecutablePath == "" {
		return nil, errors.New("Orca CLI 未就绪")
	}
	spec.ExecutablePath = resolveOrcaCLIPath(spec.ExecutablePath)
	sCtx, sCancel := context.WithCancel(context.Background())
	s := &orcaSession{
		spec:      spec,
		emit:      emit,
		sessionID: spec.ResumeSessionID,
		ctx:       sCtx,
		cancel:    sCancel,
		pollNow:   make(chan struct{}, 1),
		stateWake: make(chan struct{}, 1),
	}
	go s.run()
	return s, nil
}

type orcaSession struct {
	spec             RunSpec
	emit             func(AgentEvent)
	ctx              context.Context
	cancel           context.CancelFunc
	pollNow          chan struct{}
	stateWake        chan struct{}
	mu               sync.Mutex
	sendMu           sync.Mutex // serializes all `orca terminal send` calls on this session
	sessionID        string
	aborted          bool
	detached         bool
	steerPending     bool
	steerGraceUntil  time.Time
	steerSentAtMs    int64
	steerSentText    string
	sendInFlight     int
	lastStateWorking bool
	hotPollUntil     time.Time
	fastPollUntil    time.Time
	lastObsUpdatedAt  int64
	lastObsMsg        string
	cancelRequestedAt time.Time
}

func (o *orcaSession) markCancelRequested() {
	o.mu.Lock()
	o.cancelRequestedAt = time.Now()
	o.steerPending = false
	o.steerGraceUntil = time.Time{}
	o.mu.Unlock()
}

func (o *orcaSession) clearCancelRequested() {
	o.mu.Lock()
	o.cancelRequestedAt = time.Time{}
	o.mu.Unlock()
}

func (o *orcaSession) cancelRequestedWithin(d time.Duration) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return !o.cancelRequestedAt.IsZero() && time.Since(o.cancelRequestedAt) <= d
}

func (o *orcaSession) setWorkingState(working bool) {
	o.mu.Lock()
	o.lastStateWorking = working
	o.mu.Unlock()
}

func (o *orcaSession) isLikelyWorking() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.lastStateWorking || o.sendInFlight > 1 || (!o.steerGraceUntil.IsZero() && time.Now().Before(o.steerGraceUntil))
}

func (o *orcaSession) triggerPoll() {
	if o == nil || o.pollNow == nil {
		return
	}
	select {
	case o.pollNow <- struct{}{}:
	default:
	}
}

func (o *orcaSession) triggerStateWake() {
	if o == nil || o.stateWake == nil {
		return
	}
	select {
	case o.stateWake <- struct{}{}:
	default:
	}
}

func (o *orcaSession) TriggerFastRefresh() {
	o.triggerFastRefresh()
}

func (o *orcaSession) triggerFastRefresh() {
	if o == nil {
		return
	}
	now := time.Now()
	o.mu.Lock()
	o.hotPollUntil = now.Add(2500 * time.Millisecond)
	o.fastPollUntil = now.Add(8 * time.Second)
	o.mu.Unlock()
	o.triggerPoll()
	o.triggerStateWake()
}

func (o *orcaSession) fastPollWait() (time.Duration, bool) {
	if o == nil {
		return 0, false
	}
	now := time.Now()
	o.mu.Lock()
	hot := o.hotPollUntil
	fast := o.fastPollUntil
	o.mu.Unlock()
	if !hot.IsZero() && now.Before(hot) {
		return 35 * time.Millisecond, true
	}
	if !fast.IsZero() && now.Before(fast) {
		return 180 * time.Millisecond, true
	}
	return 0, false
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
	// Run asynchronously so CloseTask / ReviewAccept / EditTask never stall up to 2.5s waiting on the Orca CLI subprocess.
	if sid != "" && !strings.HasPrefix(sid, "orca_session_id:") {
		go func(bin, termSID string) {
			cCtx, cCancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
			defer cCancel()
			_, _, _ = runCmdSplitOutput(cCtx, "", "", bin, "terminal", "send", "--terminal", termSID, "--text", "\x03")
		}(exePath, sid)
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
		return errors.New("该 Orca 会话为 Chat 标签页，请直接在 Orca 中继续输入，星舵会自动同步")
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
	// Serialize sends per session so rapid SendInput / SendTerminalInput / resume deliveries never collide on ConPTY.
	o.sendMu.Lock()
	defer o.sendMu.Unlock()

	// Protect watcher from prematurely completing while send is in flight, and overlap read startup at 150ms.
	o.mu.Lock()
	if o.aborted || o.detached {
		o.mu.Unlock()
		return errors.New("Orca 会话已停止或已分离")
	}
	sid = o.sessionID
	o.sendInFlight++
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		if o.sendInFlight > 0 {
			o.sendInFlight--
		}
		o.mu.Unlock()
	}()
	specTimer := time.AfterFunc(150*time.Millisecond, func() {
		if !o.isStopped() {
			o.triggerFastRefresh()
		}
	})
	sendStartMs := time.Now().UnixMilli()
	err := sendOrcaTerminalInputWithOpts(ctx, exePath, sid, payload, true, false, false, o.isLikelyWorking(), false, o.spec.SubAgent)
	if err != nil {
		specTimer.Stop()
		o.mu.Lock()
		o.hotPollUntil = time.Time{}
		o.fastPollUntil = time.Time{}
		o.mu.Unlock()
		return err
	}
	specTimer.Stop()
	// Only arm steerPending + grace window AFTER send succeeds (using pre-send timestamp so fast replies never stall!).
	if !strings.HasPrefix(payload, "/") {
		o.mu.Lock()
		o.steerPending = true
		o.steerSentAtMs = sendStartMs
		o.steerSentText = payload
		o.steerGraceUntil = time.Now().Add(18 * time.Second)
		o.lastStateWorking = true
		o.mu.Unlock()
	}
	o.triggerFastRefresh()
	return nil
}

func (o *orcaSession) SendInputImmediate(ctx context.Context, text string) error {
	return o.SendTerminalInputImmediate(ctx, strings.TrimSpace(text), true, false, false)
}

// ReplyCheckpointOptions submits structured checkpoint selections to an Orca interactive TUI prompt
// (driving multi-select checkboxes, single-select menus, or Write-in cleanly based on the live screen state).
func (o *orcaSession) ReplyCheckpointOptions(ctx context.Context, selectedOptions []string, extraText string, fallbackCombined string) (retErr error) {
	o.mu.Lock()
	if o.aborted || o.detached {
		o.mu.Unlock()
		return errors.New("Orca 会话已停止或已分离")
	}
	sid := o.sessionID
	exePath := o.spec.ExecutablePath
	o.mu.Unlock()

	if sid == "" || strings.HasPrefix(sid, "orca_session_id:") {
		return o.SendInput(ctx, fallbackCombined)
	}

	screen, _, _, err := ReadOrcaTerminalScreen(ctx, exePath, sid)
	if err != nil || strings.TrimSpace(screen) == "" {
		return o.SendInput(ctx, fallbackCombined)
	}
	pq := parseOrcaTerminalQuestion(strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n"), "")
	if !pq.HasInteractiveMenu && !pq.InWriteInMode {
		return o.SendInput(ctx, fallbackCombined)
	}

	// Serialize multi-step checkpoint keystrokes via sendMu (acquired AFTER o.SendInput fallbacks above to avoid self-deadlock).
	o.sendMu.Lock()
	defer o.sendMu.Unlock()

	o.mu.Lock()
	if o.aborted || o.detached {
		o.mu.Unlock()
		return errors.New("Orca 会话已停止或已分离")
	}
	sid = o.sessionID
	o.sendInFlight++
	o.mu.Unlock()
	cpStartMs := time.Now().UnixMilli()
	defer func() {
		o.mu.Lock()
		if o.sendInFlight > 0 {
			o.sendInFlight--
		}
		if retErr == nil {
			o.steerPending = true
			o.steerSentAtMs = cpStartMs
			o.steerSentText = ""
			o.steerGraceUntil = time.Now().Add(18 * time.Second)
		}
		o.mu.Unlock()
		if retErr == nil {
			o.triggerFastRefresh()
		}
	}()

	sendKey := func(rawSeq string, pause time.Duration) error {
		if err := SendOrcaTerminalInput(ctx, exePath, sid, rawSeq, false, false, true); err != nil {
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

	// Case 1: TUI is already inside Write-in (`Your answer:` prompt open) -> send verbatim text + Enter
	if pq.InWriteInMode {
		return SendOrcaTerminalInput(ctx, exePath, sid, strings.TrimSpace(fallbackCombined), true, false, false)
	}

	// Map selected option labels back to parsed menu item numbers (OptionNums)
	var matchedIndices []int
	matchedSet := map[int]bool{}
	for _, sel := range selectedOptions {
		selNorm := strings.TrimSpace(sel)
		if selNorm == "" {
			continue
		}
		selLabel := selNorm
		if idxSep := strings.Index(selNorm, " — "); idxSep > 0 {
			selLabel = strings.TrimSpace(selNorm[:idxSep])
		}
		for idx, opt := range pq.Options {
			optNorm := strings.TrimSpace(opt)
			optLabel := optNorm
			if idxSep := strings.Index(optNorm, " — "); idxSep > 0 {
				optLabel = strings.TrimSpace(optNorm[:idxSep])
			}
			if optNorm == selNorm || optLabel == selLabel || (len([]rune(selLabel)) >= 6 && (strings.HasPrefix(optNorm, selLabel) || strings.HasPrefix(selLabel, optNorm))) {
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

	curIdx := pq.CursorIndex
	if curIdx <= 0 {
		curIdx = 1
	}
	hasExtra := strings.TrimSpace(extraText) != ""

	// Case 2: Multi-select checkbox menu (`1. [ ] ...`) with ONLY option checkboxes selected -> sync toggles (check & uncheck) & submit!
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
		return SendOrcaTerminalInput(ctx, exePath, sid, strings.TrimSpace(fallbackCombined), true, false, false)
	}

	// Fallback: send combined text directly
	return SendOrcaTerminalInput(ctx, exePath, sid, strings.TrimSpace(fallbackCombined), true, false, false)
}

// SendOrcaTerminalInput forwards raw PTY keystrokes, interrupt signals, or submitted lines directly to an Orca terminal.
func SendOrcaTerminalInput(ctx context.Context, exePath, termID, text string, enter, interrupt, raw bool) error {
	return SendOrcaTerminalInputWithOpts(ctx, exePath, termID, text, enter, interrupt, raw, false, "")
}

// SendOrcaTerminalInputWithOpts extends SendOrcaTerminalInput with immediate-send support (e.g. Antigravity Alt+M flush).
func SendOrcaTerminalInputWithOpts(ctx context.Context, exePath, termID, text string, enter, interrupt, raw, immediate bool, subAgent string) error {
	tid := strings.TrimSpace(termID)
	alreadyWorking := false
	if enter && !raw && !interrupt && strings.TrimSpace(text) != "" && !strings.HasPrefix(strings.TrimSpace(text), "/") && tid != "" {
		if v, ok := orcaRecentPromptSendAt.Load(tid); ok {
			if ts, ok := v.(time.Time); ok && time.Since(ts) < 15*time.Second {
				alreadyWorking = true
			}
		}
	}
	return sendOrcaTerminalInputWithOpts(ctx, exePath, termID, text, enter, interrupt, raw, alreadyWorking, immediate, subAgent)
}

func isAntigravitySubAgent(subAgent string) bool {
	low := strings.ToLower(strings.TrimSpace(subAgent))
	return low == "antigravity" || low == "agy"
}

func orcaScreenShowsAltMImmediateHint(tail []string) bool {
	if len(tail) == 0 {
		return false
	}
	start := 0
	if len(tail) > 22 {
		start = len(tail) - 22
	}
	for _, raw := range tail[start:] {
		plain := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(raw, ""))
		if plain == "" {
			continue
		}
		if strings.Contains(strings.ToLower(plain), "alt+m to send immediately") {
			return true
		}
	}
	return false
}

func orcaScreenHasAltMQueuedItem(tail []string, subAgent string) bool {
	if orcaScreenShowsAltMImmediateHint(tail) {
		return true
	}
	if !isAntigravitySubAgent(subAgent) || len(tail) == 0 {
		return false
	}
	start := 0
	if len(tail) > 20 {
		start = len(tail) - 20
	}
	for _, raw := range tail[start:] {
		plain := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(raw, ""))
		if isOrcaQueuedPromptLine(plain) {
			return true
		}
	}
	return false
}

// maybeFlushOrcaImmediateSend checks whether a mid-turn follow-up prompt was placed into the CLI's
// internal queue with `(alt+m to send immediately)` (Antigravity CLI `agy`), and if so sends raw
// Alt+M (`\x1bm`) to flush it immediately into the active turn. It NEVER sends `\x1bm` unless the
// live screen confirms an Alt+M-capable queued prompt, keeping Claude/Codex/Cursor/OpenCode 100% safe.
func maybeFlushOrcaImmediateSend(ctx context.Context, exePath, termID, subAgent string) {
	readTail := func() ([]string, bool) {
		pCtx, pCancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		rawScr, _, pErr := runCmdSplitOutput(pCtx, "", "", exePath, "terminal", "read", "--terminal", termID, "--screen", "--json")
		pCancel()
		if pErr != nil {
			return nil, false
		}
		sResp, sOK := parseOrcaTerminalReadResp(rawScr)
		if !sOK || len(sResp.Result.Terminal.Tail) == 0 {
			return nil, false
		}
		return sResp.Result.Terminal.Tail, true
	}
	for attempt := 0; attempt < 3; attempt++ {
		if attempt == 0 {
			time.Sleep(180 * time.Millisecond)
		} else if attempt == 1 {
			time.Sleep(280 * time.Millisecond)
		} else {
			time.Sleep(380 * time.Millisecond)
		}
		tail, ok := readTail()
		if !ok {
			continue
		}
		if !orcaScreenHasAltMQueuedItem(tail, subAgent) {
			if attempt < 2 && isAntigravitySubAgent(subAgent) {
				continue
			}
			return
		}
		mCtx, mCancel := context.WithTimeout(ctx, 4*time.Second)
		_, _, mErr := runCmdSplitOutput(mCtx, "", "", exePath, "terminal", "send", "--terminal", termID, "--text", "\x1bm", "--json")
		mCancel()
		if mErr != nil {
			return
		}
		time.Sleep(240 * time.Millisecond)
		if tail2, ok2 := readTail(); ok2 && orcaScreenShowsAltMImmediateHint(tail2) {
			mCtx2, mCancel2 := context.WithTimeout(ctx, 4*time.Second)
			_, _, _ = runCmdSplitOutput(mCtx2, "", "", exePath, "terminal", "send", "--terminal", termID, "--text", "\x1bm", "--json")
			mCancel2()
		}
		return
	}
}

func sendOrcaTerminalInput(ctx context.Context, exePath, termID, text string, enter, interrupt, raw, alreadyWorking bool) error {
	return sendOrcaTerminalInputWithOpts(ctx, exePath, termID, text, enter, interrupt, raw, alreadyWorking, false, "")
}

func sendOrcaTerminalInputWithOpts(ctx context.Context, exePath, termID, text string, enter, interrupt, raw, alreadyWorking, immediate bool, subAgent string) error {
	exePath = resolveOrcaCLIPath(exePath)
	termID = strings.TrimSpace(termID)
	if exePath == "" {
		return errors.New("Orca CLI 未就绪")
	}
	if termID == "" || strings.HasPrefix(termID, "orca_session_id:") {
		return errors.New("当前会话不支持直接终端键盘交互")
	}
	if interrupt {
		out, errOut, err := runCmdSplitOutput(ctx, "", "", exePath, "terminal", "send", "--terminal", termID, "--interrupt", "--json")
		if err == nil {
			return nil
		}
		// Fallback for older Orca hosts without --interrupt: send verbatim Ctrl+C (0x03)
		out2, errOut2, err2 := runCmdSplitOutput(ctx, "", "", exePath, "terminal", "send", "--terminal", termID, "--text", "\x03", "--json")
		if err2 == nil {
			return nil
		}
		return fmt.Errorf("发送中断信号失败: %s (%v)", truncateLine(formatCmdErrDetail(out, errOut)+" / "+formatCmdErrDetail(out2, errOut2), 160), err2)
	}
	if raw {
		if text == "" {
			return nil
		}
		out, errOut, err := runCmdSplitOutput(ctx, "", "", exePath, "terminal", "send", "--terminal", termID, "--text", text, "--json")
		if err != nil {
			return fmt.Errorf("发送终端按键失败: %s (%v)", truncateLine(formatCmdErrDetail(out, errOut), 160), err)
		}
		return nil
	}
	if enter && text == "" {
		out, errOut, err := runCmdSplitOutput(ctx, "", "", exePath, "terminal", "send", "--terminal", termID, "--text", "\r", "--json")
		if err != nil {
			return fmt.Errorf("发送回车失败: %s (%v)", truncateLine(formatCmdErrDetail(out, errOut), 160), err)
		}
		return nil
	}
	trimText := strings.TrimSpace(text)
	isNormalPrompt := enter && !raw && !interrupt && trimText != "" && !strings.HasPrefix(trimText, "/")
	_, noWaitSubmit := orcaNoWaitSubmitExes.Load(exePath)
	buildArgs := func(withWaitSubmit bool) []string {
		a := []string{"terminal", "send", "--terminal", termID, "--text", text}
		if enter {
			a = append(a, "--enter")
			if withWaitSubmit {
				// Observe submission briefly when idle (never resends on timeout) so we know immediately whether ConPTY dropped Enter.
				a = append(a, "--wait-submit", "2")
			}
		}
		return append(a, "--json")
	}
	usedWaitSubmit := isNormalPrompt && !noWaitSubmit && !alreadyWorking
	out, errOut, err := runCmdSplitOutput(ctx, "", "", exePath, buildArgs(usedWaitSubmit)...)
	receipt := parseOrcaTerminalSendResp(out)
	if err == nil && receipt.hasJSON && receipt.explicitFail {
		err = errors.New(receipt.errMsg)
	}
	if err != nil && usedWaitSubmit {
		detail := formatCmdErrDetail(out, errOut)
		if detail == "" && receipt.errMsg != "" {
			detail = receipt.errMsg
		}
		if isOrcaUnknownFlagErr(detail, "wait-submit") {
			// Older Orca CLI binary does not support --wait-submit: remember & retry once cleanly without it!
			orcaNoWaitSubmitExes.Store(exePath, true)
			usedWaitSubmit = false
			out, errOut, err = runCmdSplitOutput(ctx, "", "", exePath, buildArgs(false)...)
			receipt = parseOrcaTerminalSendResp(out)
			if err == nil && receipt.hasJSON && receipt.explicitFail {
				err = errors.New(receipt.errMsg)
			}
		} else if isOrcaWaitSubmitUnsupportedErr(detail) {
			// Newer Orca CLI refused --wait-submit before sending ANY input (e.g. older orca-terminal-host or
			// runtime_unavailable verifying prompt-delivery support): retry once cleanly without --wait-submit.
			usedWaitSubmit = false
			out, errOut, err = runCmdSplitOutput(ctx, "", "", exePath, buildArgs(false)...)
			receipt = parseOrcaTerminalSendResp(out)
			if err == nil && receipt.hasJSON && receipt.explicitFail {
				err = errors.New(receipt.errMsg)
			}
		}
	}
	finishNormalPrompt := func(baselineWorkingHint bool) error {
		if isNormalPrompt {
			orcaRecentPromptSendAt.Store(termID, time.Now())
			// Never waste 840ms + 3 extra subprocesses probing for Alt+M when Orca already confirmed
			// `receipt.submitted == true` on an idle prompt! Only check Alt+M when the agent was busy
			// or submission was unconfirmed on Antigravity CLI.
			needAltMCheck := immediate && (alreadyWorking || baselineWorkingHint || (!receipt.submitted && isAntigravitySubAgent(subAgent)))
			if needAltMCheck {
				maybeFlushOrcaImmediateSend(ctx, exePath, termID, subAgent)
			}
		}
		return nil
	}
	if err != nil {
		detail := formatCmdErrDetail(out, errOut)
		if detail == "" && receipt.errMsg != "" {
			detail = receipt.errMsg
		}
		// If Orca refuses text+enter because an interactive menu/picker is open (agent_prompt_blocked),
		// fall back to bracketed-pasted (for multi-line) raw text + Enter so the user can answer menus smoothly.
		if enter && strings.Contains(strings.ToLower(detail), "agent_prompt_blocked") {
			rawPayload := strings.ReplaceAll(text, "\r\n", "\n")
			if strings.Contains(rawPayload, "\n") {
				rawPayload = "\x1b[200~" + rawPayload + "\x1b[201~"
			}
			if _, _, e1 := runCmdSplitOutput(ctx, "", "", exePath, "terminal", "send", "--terminal", termID, "--text", rawPayload, "--json"); e1 == nil {
				time.Sleep(150 * time.Millisecond)
				if _, _, e2 := runCmdSplitOutput(ctx, "", "", exePath, "terminal", "send", "--terminal", termID, "--text", "\r", "--json"); e2 == nil {
					return finishNormalPrompt(true)
				} else {
					return fmt.Errorf("发送文本后补发回车失败: %v", e2)
				}
			}
		}
		// On busy Windows ConPTY, --wait-submit can time out even after delivering the bytes: probe screen once before failing!
		if isNormalPrompt && usedWaitSubmit && !IsOrcaTerminalGoneErr(detail, err) {
			probeCtx, probeCancel := context.WithTimeout(ctx, 2500*time.Millisecond)
			rawScr, _, probeErr := runCmdSplitOutput(probeCtx, "", "", exePath, "terminal", "read", "--terminal", termID, "--screen", "--json")
			probeCancel()
			if probeErr == nil {
				if sResp, sOK := parseOrcaTerminalReadResp(rawScr); sOK && len(sResp.Result.Terminal.Tail) > 0 {
					tail := sResp.Result.Terminal.Tail
					if dirty := orcaInputBoxDirtyContent(tail); dirty != "" && orcaDirtyMatchesSent(dirty, trimText) {
						eCtx, eCancel := context.WithTimeout(ctx, 4*time.Second)
						_, _, _ = runCmdSplitOutput(eCtx, "", "", exePath, "terminal", "send", "--terminal", termID, "--text", "\r", "--json")
						eCancel()
						return finishNormalPrompt(true)
					}
					if (strings.Contains(strings.ToLower(detail), "timeout") || strings.Contains(strings.ToLower(detail), "timed out") || strings.Contains(strings.ToLower(detail), "queued")) &&
						orcaScreenShowsSubmittedOrWorking(tail, trimText) {
						return finishNormalPrompt(true)
					}
				}
			}
		}
		return fmt.Errorf("发送到 Orca 终端失败: %s (%v)", truncateLine(detail, 160), err)
	}
	// Fast path for mid-turn queued follow-ups: when Orca confirms the agent was already working
	// (`baselineExplicitWorkingStartedAt != null`) AND both paste + Enter were accepted (`enteredAt > 0`),
	// CLIs like Antigravity/Claude queue the message in-place without emitting a second `turn_started`.
	// Return immediately instead of sleeping + probing + risking a duplicate raw re-send!
	if isNormalPrompt && !receipt.submitted && receipt.hasPromptReceipt && !receipt.explicitFail && receipt.accepted && receipt.enteredAt > 0 && receipt.baselineWorking {
		return finishNormalPrompt(true)
	}
	// If Orca accepted the input bytes without observing turn_started, inspect the live screen so we can
	// (a) nudge a bare \r when Enter was swallowed, (b) fallback once via raw text+\r when agentPrompt dropped it,
	// or (c) fail loudly instead of silently losing the user's prompt!
	if isNormalPrompt && !receipt.submitted {
		time.Sleep(240 * time.Millisecond)
		readScreen := func() ([]string, bool) {
			pCtx, pCancel := context.WithTimeout(ctx, 2500*time.Millisecond)
			rawScr, _, pErr := runCmdSplitOutput(pCtx, "", "", exePath, "terminal", "read", "--terminal", termID, "--screen", "--json")
			pCancel()
			if pErr != nil {
				return nil, false
			}
			sResp, sOK := parseOrcaTerminalReadResp(rawScr)
			if !sOK || len(sResp.Result.Terminal.Tail) == 0 {
				return nil, false
			}
			return sResp.Result.Terminal.Tail, true
		}
		if tail, ok := readScreen(); ok {
			if dirty := orcaInputBoxDirtyContent(tail); dirty != "" && orcaDirtyMatchesSent(dirty, trimText) {
				eCtx, eCancel := context.WithTimeout(ctx, 4*time.Second)
				_, _, _ = runCmdSplitOutput(eCtx, "", "", exePath, "terminal", "send", "--terminal", termID, "--text", "\r", "--json")
				eCancel()
				return finishNormalPrompt(true)
			}
			if orcaScreenShowsSubmittedOrWorking(tail, trimText) {
				return finishNormalPrompt(true)
			}
			// Orca explicitly supports turn-start observation for this provider, yet neither turn_started nor
			// screen echo/work appeared and the composer is completely empty -> retry once via raw text + \r!
			canVerifyDelivery := receipt.hasPromptReceipt &&
				receipt.provider != "" && receipt.provider != "unsupported" && receipt.provider != "old-host" &&
				receipt.observation != "unsupported"
			if canVerifyDelivery {
				rawPayload := strings.ReplaceAll(text, "\r\n", "\n")
				if strings.Contains(rawPayload, "\n") {
					rawPayload = "\x1b[200~" + rawPayload + "\x1b[201~"
				}
				fCtx, fCancel := context.WithTimeout(ctx, 6*time.Second)
				_, _, e1 := runCmdSplitOutput(fCtx, "", "", exePath, "terminal", "send", "--terminal", termID, "--text", rawPayload, "--json")
				fCancel()
				if e1 == nil {
					time.Sleep(180 * time.Millisecond)
					eCtx, eCancel := context.WithTimeout(ctx, 4*time.Second)
					_, _, e2 := runCmdSplitOutput(eCtx, "", "", exePath, "terminal", "send", "--terminal", termID, "--text", "\r", "--json")
					eCancel()
					if e2 == nil {
						time.Sleep(900 * time.Millisecond)
						if tail2, ok2 := readScreen(); ok2 {
							if dirty2 := orcaInputBoxDirtyContent(tail2); dirty2 != "" && orcaDirtyMatchesSent(dirty2, trimText) {
								eCtx2, eCancel2 := context.WithTimeout(ctx, 4*time.Second)
								_, _, _ = runCmdSplitOutput(eCtx2, "", "", exePath, "terminal", "send", "--terminal", termID, "--text", "\r", "--json")
								eCancel2()
								return finishNormalPrompt(true)
							}
							if orcaScreenShowsSubmittedOrWorking(tail2, trimText) {
								return finishNormalPrompt(true)
							}
						}
					}
				}
				return errors.New("Orca 终端未确认收到该输入（可能与旧版终端进程失联，原内容已保留在输入框，请重试或在 Orca 中检查该标签页）")
			}
		}
	}
	return finishNormalPrompt(false)
}

// ClearOrcaRecentPromptSend clears the cached recent-send hint for termID once a turn settles idle
// so the next queued follow-up prompt is verified cleanly with `--wait-submit`.
func ClearOrcaRecentPromptSend(termID string) {
	if tid := strings.TrimSpace(termID); tid != "" {
		orcaRecentPromptSendAt.Delete(tid)
	}
}

var (
	orcaNoWaitSubmitExes   sync.Map
	orcaRecentPromptSendAt sync.Map
)

func isOrcaUnknownFlagErr(detail, flag string) bool {
	low := strings.ToLower(detail)
	if !strings.Contains(low, strings.ToLower(flag)) {
		return false
	}
	return strings.Contains(low, "unknown") || strings.Contains(low, "unexpected") || strings.Contains(low, "unrecognized") || strings.Contains(low, "invalid")
}

// isOrcaWaitSubmitUnsupportedErr reports whether a newer Orca CLI refused `--wait-submit` before
// writing any bytes to the terminal (for example when talking to an older `orca-terminal-host` or
// when prompt-delivery capability verification returns `runtime_unavailable`). Because Orca guarantees
// no input was sent, retrying once without `--wait-submit` is safe and will not duplicate input.
func isOrcaWaitSubmitUnsupportedErr(detail string) bool {
	low := strings.ToLower(strings.TrimSpace(detail))
	if low == "" {
		return false
	}
	if strings.Contains(low, "prompt-delivery") {
		return strings.Contains(low, "no input was") ||
			strings.Contains(low, "could not verify") ||
			strings.Contains(low, "runtime_unavailable") ||
			strings.Contains(low, "unsupported") ||
			strings.Contains(low, "not supported") ||
			strings.Contains(low, "does not support") ||
			strings.Contains(low, "refused") ||
			strings.Contains(low, "old-host") ||
			strings.Contains(low, "older host")
	}
	if strings.Contains(low, "wait-submit") || strings.Contains(low, "old-host") || strings.Contains(low, "older host") {
		return strings.Contains(low, "no input was") ||
			strings.Contains(low, "unsupported") ||
			strings.Contains(low, "not supported") ||
			strings.Contains(low, "does not support") ||
			strings.Contains(low, "refused")
	}
	return false
}

type orcaSendReceipt struct {
	hasJSON          bool
	explicitFail     bool
	accepted         bool
	submitted        bool
	hasPromptReceipt bool
	baselineWorking  bool
	enteredAt        int64
	observation      string
	provider         string
	errMsg           string
}

// parseOrcaTerminalSendResp parses `orca terminal send --json` output so exit-0 failures or unsubmitted
// receipts are never silently ignored (supporting both Orca's `result.send.prompt` receipt and legacy shapes).
func parseOrcaTerminalSendResp(raw []byte) orcaSendReceipt {
	s := strings.TrimSpace(string(raw))
	idx := strings.IndexByte(s, '{')
	if idx < 0 {
		return orcaSendReceipt{}
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s[idx:]), &m); err != nil {
		return orcaSendReceipt{}
	}
	r := orcaSendReceipt{hasJSON: true}
	if okVal, hasOK := m["ok"].(bool); hasOK && !okVal {
		r.explicitFail = true
	}
	if errVal, ok := m["error"].(string); ok && strings.TrimSpace(errVal) != "" {
		r.explicitFail = true
		r.errMsg = strings.TrimSpace(errVal)
	} else if errMap, ok := m["error"].(map[string]any); ok {
		r.explicitFail = true
		if code, _ := errMap["code"].(string); code != "" {
			r.errMsg = code
		}
		if msg, _ := errMap["message"].(string); msg != "" {
			if r.errMsg != "" {
				r.errMsg += ": " + msg
			} else {
				r.errMsg = msg
			}
		}
	}
	// Check top-level or nested `result` / `result.send` / `result.send.prompt` fields across Orca CLI versions.
	checkMap := func(obj map[string]any) {
		if obj == nil {
			return
		}
		if b, ok := obj["submitted"].(bool); ok && b {
			r.submitted = true
		}
		if b, ok := obj["turnStarted"].(bool); ok && b {
			r.submitted = true
		}
		if st, ok := obj["submissionState"].(string); ok {
			low := strings.ToLower(strings.TrimSpace(st))
			if low == "submitted" || low == "started" || low == "turn_started" {
				r.submitted = true
			}
		}
		if st, ok := obj["state"].(string); ok {
			low := strings.ToLower(strings.TrimSpace(st))
			if low == "submitted" || low == "working" || low == "running" {
				r.submitted = true
			}
		}
		if stages, ok := obj["stages"].([]any); ok {
			for _, item := range stages {
				if st, ok := item.(string); ok {
					low := strings.ToLower(strings.TrimSpace(st))
					if low == "turn_started" || low == "submitted" {
						r.submitted = true
					}
				}
			}
		}
	}
	checkMap(m)
	if res, ok := m["result"].(map[string]any); ok {
		checkMap(res)
		if sub, ok := res["submission"].(map[string]any); ok {
			checkMap(sub)
		}
		if sendObj, ok := res["send"].(map[string]any); ok {
			checkMap(sendObj)
			if acc, hasAcc := sendObj["accepted"].(bool); hasAcc {
				r.accepted = acc
				if !acc {
					r.explicitFail = true
					reason, _ := sendObj["refusedReason"].(string)
					if strings.TrimSpace(reason) != "" {
						r.errMsg = strings.TrimSpace(reason)
					} else if r.errMsg == "" {
						r.errMsg = "input_refused"
					}
				}
			}
			if promptObj, ok := sendObj["prompt"].(map[string]any); ok {
				r.hasPromptReceipt = true
				if prov, _ := promptObj["provider"].(string); prov != "" {
					r.provider = strings.ToLower(strings.TrimSpace(prov))
				}
				if obs, _ := promptObj["observation"].(string); obs != "" {
					r.observation = strings.ToLower(strings.TrimSpace(obs))
				}
				if bw, ok := promptObj["baselineExplicitWorkingStartedAt"].(float64); ok && bw > 0 {
					r.baselineWorking = true
				}
				if subObj, ok := promptObj["submit"].(map[string]any); ok {
					if ent, ok := subObj["enteredAt"].(float64); ok && ent > 0 {
						r.enteredAt = int64(ent)
					}
				}
				checkMap(promptObj)
				if r.observation == "permission" && !r.submitted {
					r.explicitFail = true
					if r.errMsg == "" {
						r.errMsg = "permission: 终端正在等待权限确认，请先处理卡点后再发送"
					}
				} else if r.observation == "incarnation_replaced" && !r.submitted {
					r.explicitFail = true
					if r.errMsg == "" {
						r.errMsg = "terminal_not_found: 终端进程已重建，需要重新绑定"
					}
				}
			}
		}
	}
	return r
}

func isOrcaQueuedPromptLine(plain string) bool {
	if !strings.HasPrefix(plain, "▸ ") {
		return false
	}
	low := strings.ToLower(plain)
	return !strings.HasPrefix(low, "▸ thought")
}

// orcaScreenHasQueuedMessages reports whether the live terminal screen currently displays
// mid-turn queued follow-up messages (e.g. Antigravity `▸ <msg> (alt+m to send immediately)` / `Press up to edit queued messages`).
func orcaScreenHasQueuedMessages(tail []string) bool {
	if len(tail) == 0 {
		return false
	}
	start := max(0, len(tail)-20)
	for i := start; i < len(tail); i++ {
		plain := strings.TrimSpace(orcaANSIRe.ReplaceAllString(tail[i], ""))
		if plain == "" {
			continue
		}
		low := strings.ToLower(plain)
		if strings.Contains(low, "press up to edit queued messages") || strings.Contains(low, "alt+m to send immediately") {
			return true
		}
		if isOrcaQueuedPromptLine(plain) {
			return true
		}
	}
	return false
}

// orcaScreenShowsSubmittedOrWorking inspects the live terminal screen tail after a send to check whether
// the agent is visibly working on a new turn or has already echoed/queued the submitted user prompt.
func orcaScreenShowsSubmittedOrWorking(tail []string, trimText string) bool {
	if len(tail) == 0 {
		return false
	}
	// Identify the bottom active composer prompt row so we only treat echoed prompts ABOVE it as submitted turns.
	bottomPromptIdx := -1
	scanStart := max(0, len(tail)-18)
	for i := len(tail) - 1; i >= scanStart; i-- {
		plain := strings.TrimSpace(orcaANSIRe.ReplaceAllString(tail[i], ""))
		if plain == "" || isOrcaFullWidthRuleLine(plain) || isOrcaFooterOrChrome(plain) {
			continue
		}
		if strings.HasPrefix(plain, ">") || strings.HasPrefix(plain, "❯") || strings.HasPrefix(plain, "›") {
			bottomPromptIdx = i
			break
		}
	}
	// 1. Check bottom activity / hint lines for unmistakable active-turn or queued-message indicators
	//    (e.g. `esc to cancel`, any Braille spinner U+2800-U+28FF like `⣟ Running command...`, or queued prompt hint).
	hintStart := max(0, len(tail)-18)
	for i := hintStart; i < len(tail); i++ {
		plain := strings.TrimSpace(orcaANSIRe.ReplaceAllString(tail[i], ""))
		if plain == "" {
			continue
		}
		low := strings.ToLower(plain)
		if strings.Contains(low, "esc to cancel") ||
			strings.Contains(low, "esc to interrupt") ||
			strings.Contains(low, "subagent(s)") ||
			strings.Contains(low, "press up to edit queued messages") ||
			strings.Contains(low, "alt+m to send immediately") {
			return true
		}
		runes := []rune(plain)
		if len(runes) > 0 && runes[0] >= 0x2800 && runes[0] <= 0x28FF {
			return true
		}
	}
	// 2. Check the last few transcript lines above the bottom composer for an echoed or queued user prompt (`> <sent>` / `▸ <sent>`).
	if trimText != "" {
		upperEnd := len(tail)
		if bottomPromptIdx >= 0 {
			upperEnd = bottomPromptIdx
		}
		upperStart := max(0, upperEnd-24)
		for i := upperEnd - 1; i >= upperStart; i-- {
			plain := strings.TrimSpace(orcaANSIRe.ReplaceAllString(tail[i], ""))
			if plain == "" || isOrcaFullWidthRuleLine(plain) || isOrcaFooterOrChrome(plain) {
				continue
			}
			var rest string
			if strings.HasPrefix(plain, ">") || strings.HasPrefix(plain, "❯") || strings.HasPrefix(plain, "›") {
				rest = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(plain, ">"), "❯"), "›"))
			} else if isOrcaQueuedPromptLine(plain) {
				rest = strings.TrimSpace(strings.TrimPrefix(plain, "▸"))
				if idx := strings.Index(strings.ToLower(rest), "(alt+m to send immediately)"); idx >= 0 {
					rest = strings.TrimSpace(rest[:idx])
				}
				rest = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(rest, "..."), "…"))
			}
			if rest != "" && orcaDirtyMatchesSent(rest, trimText) {
				return true
			}
		}
	}
	return false
}

// orcaDirtyMatchesSent reports whether text currently sitting unsubmitted inside a CLI composer box
// matches a prompt we just sent (prefix/substring overlap ignoring whitespace differences).
func orcaDirtyMatchesSent(dirty, sent string) bool {
	norm := func(v string) string {
		v = strings.TrimSpace(v)
		v = strings.Join(strings.Fields(v), " ")
		return strings.ToLower(v)
	}
	nd := norm(dirty)
	ns := norm(sent)
	if nd == "" || ns == "" {
		return false
	}
	if nd == ns || strings.Contains(nd, ns) || strings.Contains(ns, nd) {
		return true
	}
	// Compare first 16 runes so wrapped/truncated composer lines still match reliably.
	rd := []rune(nd)
	rs := []rune(ns)
	n := min(len(rd), len(rs))
	if n >= 6 {
		if n > 16 {
			n = 16
		}
		return string(rd[:n]) == string(rs[:n])
	}
	return false
}

// ReadOrcaTerminalScreen fetches a single rendered terminal screen snapshot and activity summary on demand.
func ReadOrcaTerminalScreen(ctx context.Context, exePath, termID string) (screen string, summary string, status string, err error) {
	scr, sum, st, _, rErr := ReadOrcaTerminalScreenWithExit(ctx, exePath, termID)
	return scr, sum, st, rErr
}

// ReadOrcaTerminalScreenWithExit fetches a single rendered terminal screen snapshot and also detects
// whether the underlying CLI (agy/claude/codex) has exited to a resume prompt inside a `--keep-open` tab.
func ReadOrcaTerminalScreenWithExit(ctx context.Context, exePath, termID string) (screen string, summary string, status string, exitResumeCmd string, err error) {
	exePath = resolveOrcaCLIPath(exePath)
	termID = strings.TrimSpace(termID)
	if exePath == "" || termID == "" || strings.HasPrefix(termID, "orca_session_id:") {
		return "", "", "", "", errors.New("Orca 终端句柄无效")
	}
	raw, errOut, runErr := runCmdSplitOutput(ctx, "", "", exePath, "terminal", "read", "--terminal", termID, "--screen", "--json")
	resp, ok := parseOrcaTerminalReadResp(raw)
	if !ok {
		if runErr != nil {
			return "", "", "", "", fmt.Errorf("读取终端画面失败: %s (%v)", truncateLine(formatCmdErrDetail(raw, errOut), 160), runErr)
		}
		return "", "", "", "", errors.New("终端画面返回为空")
	}
	st := strings.ToLower(strings.TrimSpace(resp.Result.Terminal.Status))
	exitCmd, cliExited := extractOrcaExitedResumeCommand(resp.Result.Terminal.Tail)
	if cliExited && st != "exited" {
		st = "exited"
	}
	return formatOrcaScreen(resp.Result.Terminal.Tail), extractOrcaCurrentActivity(resp.Result.Terminal.Tail), st, exitCmd, nil
}

var orcaInputPlaceholderRe = regexp.MustCompile(`(?i)^(?:type a message|ask anything|message\b|send a message|try\s+"|输入消息|问我任何)`)

// orcaInputBoxDirtyContent inspects the live bottom input box (`>` / `❯`) of a freshly booted Orca
// TUI terminal and returns any unexpected pre-filled text (such as ConPTY-mangled OSC 7501 / DA
// capability replies like "]7501;?:states=idle,working,done,blocked,error:kinds=permission,question,auth").
func orcaInputBoxDirtyContent(tail []string) string {
	if len(tail) == 0 {
		return ""
	}
	// Scan bottom 18 lines for the active prompt line (`>` or `❯`) inside the bottom input box.
	start := max(0, len(tail)-18)
	promptIdx := -1
	for i := len(tail) - 1; i >= start; i-- {
		plain := strings.TrimRight(orcaANSIRe.ReplaceAllString(tail[i], ""), " \t\r")
		tr := strings.TrimSpace(plain)
		if tr == "" || isOrcaFullWidthRuleLine(tr) || isOrcaFooterOrChrome(tr) {
			continue
		}
		if strings.HasPrefix(tr, ">") || strings.HasPrefix(tr, "❯") || strings.HasPrefix(tr, "›") {
			rest := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(tr, ">"), "❯"), "›"))
			if rest != "" && !orcaInputPlaceholderRe.MatchString(rest) {
				promptIdx = i
			}
			break
		}
	}
	if promptIdx < 0 {
		return ""
	}
	var parts []string
	for i := promptIdx; i < len(tail); i++ {
		plain := strings.TrimRight(orcaANSIRe.ReplaceAllString(tail[i], ""), " \t\r")
		tr := strings.TrimSpace(plain)
		if i > promptIdx && (tr == "" || isOrcaFullWidthRuleLine(tr) || isOrcaFooterOrChrome(tr)) {
			break
		}
		if i == promptIdx {
			tr = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(tr, ">"), "❯"), "›"))
		}
		if tr != "" && !orcaInputPlaceholderRe.MatchString(tr) {
			parts = append(parts, tr)
		}
	}
	return strings.TrimSpace(strings.Join(parts, " "))
}

// isLikelyTerminalHandshakeLeak reports whether pre-filled input text looks like an escaped
// terminal capability/color/OSC reply (e.g. OSC 7501, OSC 10/11 rgb, DA1/DA2) that leaked into stdin.
func isLikelyTerminalHandshakeLeak(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	if low == "" {
		return false
	}
	for _, sig := range []string{
		"]7501;", "7501;?:", "states=idle", "kinds=permission",
		"]10;rgb:", "]11;rgb:", "]12;rgb:", "10;rgb:", "11;rgb:",
		"[?1;", "[?6", "[>0;", "[>1;", ";1r",
	} {
		if strings.Contains(low, sig) {
			return true
		}
	}
	return false
}

// clearOrcaInitialInputNoise waits briefly after `tui-idle` so late startup OSC 7501 / DA replies
// finish landing in the PTY, then clears any leaked control text from the input box via Ctrl+E + Ctrl+U
// before StarHelm sends the initial task prompt.
func clearOrcaInitialInputNoise(ctx context.Context, exePath, termID string) {
	exePath = resolveOrcaCLIPath(exePath)
	termID = strings.TrimSpace(termID)
	if exePath == "" || termID == "" || strings.HasPrefix(termID, "orca_session_id:") {
		return
	}
	sleepCtx := func(d time.Duration) bool {
		t := time.NewTimer(d)
		defer t.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-t.C:
			return true
		}
	}
	// Give startup OSC 7501 / DA handshake responses ~300ms to finish arriving before inspecting the prompt box.
	if !sleepCtx(300 * time.Millisecond) {
		return
	}
	clearSeqs := []string{"\x05\x15", "\x01\x0b\x15"}
	for attempt := 0; attempt < len(clearSeqs); attempt++ {
		rCtx, rCancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		raw, _, _ := runCmdSplitOutput(rCtx, "", "", exePath, "terminal", "read", "--terminal", termID, "--screen", "--json")
		rCancel()
		resp, ok := parseOrcaTerminalReadResp(raw)
		if !ok {
			return
		}
		dirty := orcaInputBoxDirtyContent(resp.Result.Terminal.Tail)
		if dirty == "" {
			return
		}
		// Only clear when it's an obvious terminal handshake leak OR on a freshly launched blank session.
		_ = isLikelyTerminalHandshakeLeak(dirty)
		sCtx, sCancel := context.WithTimeout(ctx, 3*time.Second)
		_, _, _ = runCmdSplitOutput(sCtx, "", "", exePath, "terminal", "send", "--terminal", termID, "--text", clearSeqs[attempt], "--json")
		sCancel()
		if !sleepCtx(150 * time.Millisecond) {
			return
		}
	}
}

var (
	// Universal footer/statusline matchers for active background tasks, shells, terminals & subagents
	// across Antigravity (agy), Claude Code, Codex, Cursor, and generic interactive CLI agents.
	// Always requires count >= 1 ([1-9]\d*) so "0 tasks" / "0 background shells" never false-triggers.
	// Bare nouns without a qualifier (`1 task`) are restricted to TUI `(s)` plural badges (`1 task(s)`,
	// `2 subagent(s)`) so completed tool milestones like `● Checked 1 task (task-689)` or ordinary English
	// prose never masquerade as active background work.
	reLiveBgQualifiedCount  = regexp.MustCompile(`(?i)\b[1-9]\d*\s+(?:background|local|active)\s+(?:task|shell|terminal|agent|subagent|job|process|worker)(?:\(s\)|s)?\b`)
	reLiveBgParenPlural     = regexp.MustCompile(`(?i)\b[1-9]\d*\s+(?:task|shell|terminal|agent|subagent|job|process|worker)\(s\)\b`)
	reLiveBgRunningPlural   = regexp.MustCompile(`(?i)\b[1-9]\d*\s+running\s+(?:task|shell|terminal|agent|subagent|command|job|process)(?:s)?\b`)
	reLiveBgNounRunning     = regexp.MustCompile(`(?i)\b(?:background\s+(?:task|shell|terminal|agent|job)|(?:local\s+)?agent(?:s)?|subagent(?:s)?)\s+running\b`)
	reLiveBgShortcutFooter  = regexp.MustCompile(`(?i)(?:·|\|)\s*/(?:tasks|ps)\b`)
	reLiveBgClaudeManageBar = regexp.MustCompile(`(?i)↓\s*to\s+manage\b`)
)

// lineShowsActiveBackgroundWork strictly detects live TUI status-bar indicators showing that
// an agent has active background tasks/shells/subagents/timers (Antigravity, Claude Code, Codex, etc.).
func lineShowsActiveBackgroundWork(plain, compactLow string) bool {
	if plain == "" || len([]rune(compactLow)) > 200 || strings.ContainsAny(plain, "。，！？") {
		return false
	}
	// Never mistake an echoed user prompt, completed tool milestone (`● Checked 1 task (task-689)`),
	// collapsed thought summary, or markdown list bullet for TUI status chrome.
	if strings.HasPrefix(plain, "> ") || strings.HasPrefix(plain, "❯ ") || strings.HasPrefix(plain, "› ") ||
		strings.HasPrefix(plain, "● ") || strings.HasPrefix(plain, "▸ ") ||
		strings.HasPrefix(compactLow, "○ thought") ||
		strings.HasPrefix(plain, "- ") || strings.HasPrefix(plain, "* ") || strings.HasPrefix(plain, "• ") {
		return false
	}
	if reLiveBgQualifiedCount.MatchString(compactLow) ||
		reLiveBgParenPlural.MatchString(compactLow) ||
		reLiveBgRunningPlural.MatchString(compactLow) ||
		reLiveBgNounRunning.MatchString(compactLow) ||
		reLiveBgShortcutFooter.MatchString(compactLow) ||
		reLiveBgClaudeManageBar.MatchString(compactLow) ||
		strings.Contains(compactLow, "timer running") {
		return true
	}
	if strings.Contains(compactLow, "subagent(s)") && !strings.Contains(compactLow, "0 subagent(s)") {
		return true
	}
	return false
}

// orcaScreenShowsActiveWork reports whether a freshly launched Orca terminal screen already shows
// that the initial prompt was accepted and the agent is actively executing (or has queued follow-ups).
func orcaScreenShowsActiveWork(tail []string) bool {
	if len(tail) == 0 {
		return false
	}
	for _, raw := range tail {
		plain := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(raw, ""))
		if plain == "" {
			continue
		}
		low := strings.Join(strings.Fields(strings.ToLower(plain)), " ")
		if isOrcaTransientStreamingLine(plain) ||
			strings.Contains(low, "esc to cancel") ||
			strings.Contains(low, "esc to interrupt") ||
			lineShowsActiveBackgroundWork(plain, low) ||
			strings.Contains(low, "alt+m to send immediately") ||
			strings.Contains(low, "press up to edit queued messages") ||
			strings.Contains(low, "thought for ") ||
			strings.HasPrefix(plain, "● Explored ") ||
			strings.HasPrefix(plain, "● Exploring ") ||
			strings.HasPrefix(plain, "● Spawned ") ||
			strings.HasPrefix(plain, "● Read ") ||
			strings.HasPrefix(plain, "● Reading ") ||
			strings.HasPrefix(plain, "● Called ") ||
			strings.HasPrefix(plain, "● Ran ") ||
			strings.HasPrefix(plain, "● Used ") ||
			strings.HasPrefix(plain, "● Agent(") ||
			strings.HasPrefix(plain, "○ Thought for ") ||
			strings.HasPrefix(plain, "▸ Thought for ") {
			return true
		}
	}
	return false
}

// orcaScreenShowsLiveExecution strictly detects unmistakable RIGHT-NOW active agent execution on the
// live terminal screen (e.g. `esc to cancel`, live Braille spinner `⣿ Running command...`, queued `▸`
// follow-ups, active subagents/bg tasks, or hollow in-progress `○ Running (...)` without an idle prompt).
// Unlike orcaScreenShowsActiveWork, historical completed milestones (`● Ran`, `● Edited`, `▸ Thought for`)
// NEVER trigger this function, so it is safe to override stale `orca agent list` `"done"` reports without
// ever preventing genuinely finished turns from settling to StatusReview!
func orcaScreenShowsLiveExecution(tail []string) bool {
	if len(tail) == 0 {
		return false
	}
	start := 0
	if len(tail) > 24 {
		start = len(tail) - 24
	}
	sub := tail[start:]
	mainSub, footerSub := splitOrcaScreenFooter(sub)
	footerCheck := footerSub
	if len(footerCheck) == 0 {
		footerCheck = sub
	}
	hasIdleShortcutsHint := false
	// 1. Live interrupt/cancel & active background-task status-bar hints:
	// when a live TUI footer/composer is present, scope strictly to footerSub so completed assistant prose
	// or tool logs above the composer (e.g. `● Checked 1 task (task-689)` or quoting "esc to cancel")
	// can never pin a finished turn in StatusRunning forever!
	for _, raw := range footerCheck {
		plain := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(raw, ""))
		if plain == "" {
			continue
		}
		compactLow := strings.Join(strings.Fields(strings.ToLower(plain)), " ")
		if strings.Contains(compactLow, "? for shortcuts") && !strings.ContainsAny(plain, "。，！？") {
			hasIdleShortcutsHint = true
		}
		if len([]rune(compactLow)) <= 200 && !strings.ContainsAny(plain, "。，！？") &&
			!strings.HasPrefix(plain, "- ") && !strings.HasPrefix(plain, "* ") && !strings.HasPrefix(plain, "• ") &&
			!strings.HasPrefix(plain, "● ") && !strings.HasPrefix(plain, "▸ ") &&
			!strings.HasPrefix(plain, "> ") && !strings.HasPrefix(plain, "❯ ") && !strings.HasPrefix(plain, "› ") {
			if strings.Contains(compactLow, "esc to cancel") ||
				strings.Contains(compactLow, "esc to interrupt") ||
				lineShowsActiveBackgroundWork(plain, compactLow) {
				return true
			}
		}
	}
	for i, raw := range sub {
		plain := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(raw, ""))
		if plain == "" {
			continue
		}
		compactLow := strings.Join(strings.Fields(strings.ToLower(plain)), " ")
		if strings.Contains(compactLow, "? for shortcuts") && !strings.ContainsAny(plain, "。，！？") {
			hasIdleShortcutsHint = true
		}
		// 1b. Queued follow-up hint lines may sit directly above the composer divider
		if len([]rune(compactLow)) <= 200 && !strings.ContainsAny(plain, "。，！？") {
			if strings.Contains(compactLow, "press up to edit queued messages") ||
				strings.Contains(compactLow, "alt+m to send immediately") {
				return true
			}
		}
		// 2. Mid-turn queued user follow-up line (`▸ <msg>`)
		if isOrcaQueuedPromptLine(plain) {
			return true
		}
		// 3. Live Braille spinner line (e.g. `⣿ Running command...`, `⣟ Generating...`, `⠇ Thinking... 4s`)
		runes := []rune(plain)
		if len(runes) >= 3 && runes[0] >= 0x2800 && runes[0] <= 0x28FF && (runes[1] == ' ' || runes[1] == '\t') &&
			!strings.Contains(plain, "。") && !strings.Contains(compactLow, " steps ·") {
			return true
		}
		// 4. Live transient streaming text (`Generating...`, `Running command...`, `Working · ...`)
		if isOrcaTransientStreamingLine(plain) {
			return true
		}
		// 5. Live background task / subagent footer rows (single-line or multi-line wrapped)
		if isOrcaLiveSubagentLine(plain) {
			return true
		}
		if isOrcaLiveBgTaskHeaderLine(plain) {
			// Check the header line itself AND up to 4 wrapped continuation lines for "running" / "timer running".
			endJ := min(len(sub)-1, i+4)
			for j := i; j <= endJ; j++ {
				pj := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(sub[j], ""))
				if j > i && (pj == "" || isOrcaFullWidthRuleLine(pj)) {
					break
				}
				lj := strings.Join(strings.Fields(strings.ToLower(pj)), " ")
				if strings.HasSuffix(lj, "running") || strings.HasSuffix(lj, "running...") ||
					strings.Contains(lj, " running") || strings.Contains(lj, "timer running") {
					return true
				}
			}
		}
	}
	if hasIdleShortcutsHint {
		return false
	}
	// 6. Hollow in-progress tool line (`○ Running (...)`, `○ Editing (...)`) captured between spinner ticks,
	// scoped strictly to the CURRENT turn (excluding canceled/errored hollow lines from earlier turns before
	// a later `> <prompt>` turn or agent error).
	hasHollowInProgress := false
	for _, raw := range mainSub {
		plain := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(raw, ""))
		if plain == "" {
			continue
		}
		// A subsequent user turn or agent error/cancellation invalidates any earlier hollow tool line.
		if (strings.HasPrefix(plain, "> ") && strings.TrimSpace(plain[2:]) != "") ||
			(strings.HasPrefix(plain, "❯ ") && strings.TrimSpace(strings.TrimPrefix(plain, "❯ ")) != "") ||
			strings.HasPrefix(plain, "⚠ ") ||
			strings.HasPrefix(plain, "Error ID:") ||
			strings.Contains(plain, "CORTEX_STEP_STATUS_CANCELED") {
			hasHollowInProgress = false
			continue
		}
		for _, pfx := range []string{"○ Running", "○ Calling ", "○ Reading ", "○ Exploring ", "○ Writing ", "○ Searching ", "○ Editing ", "○ Fetching ", "○ Executing "} {
			if strings.HasPrefix(plain, pfx) {
				hasHollowInProgress = true
				break
			}
		}
	}
	return hasHollowInProgress
}

// OrcaScreenShowsLiveExecution reports whether a rendered Orca terminal screen currently shows live execution.
// orcaScreenShowsInterruptedIdle reports whether the live terminal screen unmistakably shows that
// the current turn was interrupted by the user (e.g. Antigravity CLI's
// `└ Interrupted · What should Antigravity CLI do instead?`, Claude Code's
// `Interrupted · What should Claude do instead?`, or Codex's `■ Conversation interrupted`)
// AND has already returned to an idle state with no live execution indicators.
func orcaScreenShowsInterruptedIdle(tail []string) bool {
	if len(tail) == 0 {
		return false
	}
	if orcaScreenShowsLiveExecution(tail) {
		return false
	}
	if pq := parseOrcaTerminalQuestion(tail, ""); pq.HasInteractiveMenu {
		return false
	}
	mainLines, _ := splitOrcaScreenFooter(tail)
	// Walk backwards from the bottom of main content. Check only the trailing content right above the
	// footer/composer, stopping immediately at any newer user prompt or completed tool/reply block so
	// historical interrupts from earlier turns NEVER false-trigger on later turns!
	checked := 0
	for i := len(mainLines) - 1; i >= 0 && checked < 2; i-- {
		plain := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(mainLines[i], ""))
		if plain == "" || isOrcaFullWidthRuleLine(plain) || orcaIdlePromptLineRe.MatchString(plain) {
			continue
		}
		low := strings.ToLower(strings.Join(strings.Fields(plain), " "))
		// Skip trailing tip / feedback hint lines that some CLIs print right beneath an interrupt notice.
		if strings.HasPrefix(low, "tip:") || strings.HasPrefix(low, "└ tip:") || strings.HasPrefix(low, "╰ tip:") ||
			strings.Contains(low, "hit /feedback") {
			continue
		}
		// Never walk past a user prompt line or a new agent milestone/thought header from a newer turn.
		if strings.HasPrefix(plain, "> ") || strings.HasPrefix(plain, "❯ ") || strings.HasPrefix(plain, "› ") ||
			strings.HasPrefix(plain, "● ") || strings.HasPrefix(plain, "○ ") || strings.HasPrefix(plain, "▸ ") {
			return false
		}
		checked++
		trimmed := strings.TrimSpace(strings.TrimLeft(low, "└╰⎿■●○•·✗✕×- "))
		if strings.HasPrefix(trimmed, "interrupted · what should") ||
			strings.HasPrefix(trimmed, "interrupted: what should") ||
			strings.HasPrefix(trimmed, "interrupted by user") ||
			strings.HasPrefix(trimmed, "[request interrupted by user") ||
			strings.HasPrefix(trimmed, "request interrupted by user") ||
			strings.HasPrefix(trimmed, "conversation interrupted") ||
			strings.HasPrefix(trimmed, "turn aborted") ||
			strings.Contains(trimmed, "what should antigravity cli do instead") ||
			strings.Contains(trimmed, "what should claude do instead") {
			return true
		}
		// Bottom-most real content line is normal output (not an interrupt notice): stop immediately.
		return false
	}
	return false
}

// OrcaScreenShowsLiveExecution reports whether a rendered Orca terminal screen shows unmistakable live execution.
func OrcaScreenShowsLiveExecution(screen string) bool {
	if strings.TrimSpace(screen) == "" {
		return false
	}
	lines := strings.Split(screen, "\n")
	if len(lines) > 28 {
		lines = lines[len(lines)-28:]
	}
	return orcaScreenShowsLiveExecution(lines)
}

// OrcaScreenShowsActiveWork reports whether a rendered Orca terminal screen shows active agent execution.
func OrcaScreenShowsActiveWork(screen string) bool {
	if strings.TrimSpace(screen) == "" {
		return false
	}
	lines := strings.Split(screen, "\n")
	if len(lines) > 36 {
		lines = lines[len(lines)-36:]
	}
	return orcaScreenShowsActiveWork(lines)
}

// verifyOrcaPromptAccepted inspects the live Orca terminal screen and agent state after a
// `terminal send --wait-submit` error to distinguish "already accepted & running" from "sitting unsubmitted
// in input box" vs "never delivered", preventing duplicate queued prompts and false EventFailed aborts.
func verifyOrcaPromptAccepted(ctx context.Context, exePath, termID string, info orcaLaunchInfo, launchStartMs int64) (accepted bool, dirtyInput bool) {
	exePath = resolveOrcaCLIPath(exePath)
	termID = strings.TrimSpace(termID)
	if exePath == "" || termID == "" || strings.HasPrefix(termID, "orca_session_id:") {
		return false, false
	}
	rCtx, rCancel := context.WithTimeout(ctx, 4*time.Second)
	raw, _, _ := runCmdSplitOutput(rCtx, "", "", exePath, "terminal", "read", "--terminal", termID, "--screen", "--json")
	rCancel()
	if resp, ok := parseOrcaTerminalReadResp(raw); ok && len(resp.Result.Terminal.Tail) > 0 {
		if orcaScreenShowsActiveWork(resp.Result.Terminal.Tail) {
			return true, false
		}
		if d := orcaInputBoxDirtyContent(resp.Result.Terminal.Tail); d != "" && !isLikelyTerminalHandshakeLeak(d) {
			dirtyInput = true
		}
	}
	stCtx, stCancel := context.WithTimeout(ctx, 4*time.Second)
	st := queryOrcaAgentStateOnce(stCtx, exePath, info)
	stCancel()
	if st.Found && st.ExactMatch {
		switch st.State {
		case "working", "running", "waiting", "needs_input", "approval":
			return true, false
		case "done", "idle", "completed":
			if st.UpdatedAt > launchStartMs && (st.LastAssistantMessage != "" || st.OrcaSessionID != "") {
				return true, false
			}
		}
	}
	return false, dirtyInput
}

// ReadOrcaTerminalFullScreen fetches the crisp current rendered frame (--screen), backfills Turn 1..N from
// the agent's local transcript (immune to Orca's scroll viewport and 2,000-line PTY ring buffer), or pages
// Orca's append-only cursor stream scrollback (`--cursor <oldestCursor> --limit 1000`).
func ReadOrcaTerminalFullScreen(ctx context.Context, exePath, termID string) (screen string, summary string, status string, err error) {
	scr, sum, st, _, err := ReadOrcaTerminalFullScreenForTask(ctx, exePath, termID, "", "")
	return scr, sum, st, err
}

// ReadOrcaTerminalFullScreenForTask resolves the authoritative Turn 1..N conversation history for a task's
// Orca terminal independent of where the user's scrollbar happens to sit inside Orca Desktop.
func ReadOrcaTerminalFullScreenForTask(ctx context.Context, exePath, termID, taskID, resumeCmd string) (screen string, summary string, status string, fromTranscript bool, err error) {
	exePath = resolveOrcaCLIPath(exePath)
	termID = strings.TrimSpace(termID)
	if exePath == "" || termID == "" || strings.HasPrefix(termID, "orca_session_id:") {
		return "", "", "", false, errors.New("Orca 终端句柄无效")
	}
	screenRaw, screenErrO, screenErr := runCmdSplitOutput(ctx, "", "", exePath, "terminal", "read", "--terminal", termID, "--screen", "--json")
	sResp, sOK := parseOrcaTerminalReadResp(screenRaw)
	if !sOK {
		if screenErr != nil {
			return "", "", "", false, fmt.Errorf("读取终端完整历史失败: %s (%v)", truncateLine(formatCmdErrDetail(screenRaw, screenErrO), 160), screenErr)
		}
		return "", "", "", false, errors.New("终端画面返回为空")
	}
	curScreen := formatOrcaScreen(sResp.Result.Terminal.Tail)
	summary = extractOrcaCurrentActivity(sResp.Result.Terminal.Tail)
	status = strings.ToLower(strings.TrimSpace(sResp.Result.Terminal.Status))
	if _, cliExited := extractOrcaExitedResumeCommand(sResp.Result.Terminal.Tail); cliExited && status != "exited" {
		status = "exited"
	}
	if IsOrcaTUIPickerScreen(curScreen) {
		return curScreen, summary, status, false, nil
	}

	// Step 1: Resolve the authoritative Turn 1..N local transcript FIRST (immune to Orca viewport scrolling
	// and Orca's 2,000-line PTY ring buffer truncation).
	tMeta := sResp.Result.Terminal
	var transcriptHist string
	if strings.TrimSpace(taskID) != "" || strings.TrimSpace(resumeCmd) != "" || tMeta.Truncated {
		tCtx, tCancel := context.WithTimeout(ctx, 8*time.Second)
		transcriptHist = loadOrcaTranscriptHistory(tCtx, exePath, termID, taskID, resumeCmd, curScreen)
		tCancel()
	}
	if transcriptHist != "" {
		return combineOrcaTranscriptWithLiveFrame(transcriptHist, curScreen), summary, status, true, nil
	}

	// Step 2: Otherwise page Orca's append-only retained stream scrollback (`--cursor <oldestCursor> --limit 1000`),
	// which is independent of where the user scrolled inside Orca Desktop's viewport.
	// NOTE: Calling `orca terminal read --limit 1000` WITHOUT `--cursor` returns only the ~50-line current viewport!
	// If curScreen ALREADY starts with the CLI boot banner, nothing has scrolled off the top yet — NEVER prepend
	// raw `--cursor` redraw fragments onto a fresh viewport (which would duplicate boot logos & partial prompts)!
	if linesStartWithCLIBanner(strings.Split(curScreen, "\n")) {
		return CleanOrcaStartupPreamble(curScreen), summary, status, false, nil
	}
	var streamLines []string
	if tMeta.OldestCursor.Valid && tMeta.LatestCursor.Valid && tMeta.LatestCursor.Value > tMeta.OldestCursor.Value {
		cur := tMeta.OldestCursor.Value
		latest := tMeta.LatestCursor.Value
		for page := 0; page < 6; page++ {
			if ctx.Err() != nil {
				break
			}
			pCtx, pCancel := context.WithTimeout(ctx, 4*time.Second)
			pRaw, _, _ := runCmdSplitOutput(pCtx, "", "", exePath, "terminal", "read", "--terminal", termID, "--cursor", fmt.Sprintf("%d", cur), "--limit", "1000", "--json")
			pCancel()
			pResp, pOK := parseOrcaTerminalReadResp(pRaw)
			if !pOK || len(pResp.Result.Terminal.Tail) == 0 {
				break
			}
			streamLines = append(streamLines, pResp.Result.Terminal.Tail...)
			pt := pResp.Result.Terminal
			if !pt.Limited || !pt.NextCursor.Valid || pt.NextCursor.Value <= cur || pt.NextCursor.Value >= latest {
				break
			}
			cur = pt.NextCursor.Value
		}
	}

	stitched := curScreen
	if len(streamLines) > 0 {
		stitched = stitchOrcaHistoryAndScreen(streamLines, curScreen)
	}
	return stitched, summary, status, false, nil
}

func (o *orcaSession) SendTerminalInput(ctx context.Context, text string, enter, interrupt, raw bool) error {
	return o.sendTerminalInputInternal(ctx, text, enter, interrupt, raw, false)
}

func (o *orcaSession) SendTerminalInputImmediate(ctx context.Context, text string, enter, interrupt, raw bool) error {
	return o.sendTerminalInputInternal(ctx, text, enter, interrupt, raw, true)
}

func (o *orcaSession) sendTerminalInputInternal(ctx context.Context, text string, enter, interrupt, raw, immediate bool) error {
	o.sendMu.Lock()
	defer o.sendMu.Unlock()

	o.mu.Lock()
	if o.aborted || o.detached {
		o.mu.Unlock()
		return errors.New("Orca 会话已停止或已分离")
	}
	sid := o.sessionID
	exePath := o.spec.ExecutablePath
	subAgent := o.spec.SubAgent
	o.sendInFlight++
	o.mu.Unlock()
	defer func() {
		o.mu.Lock()
		if o.sendInFlight > 0 {
			o.sendInFlight--
		}
		o.mu.Unlock()
	}()
	// Overlap `orca.exe terminal read` startup (~140ms) with `orca.exe terminal send` teardown to cut response latency in half!
	specTimer := time.AfterFunc(150*time.Millisecond, func() {
		if !o.isStopped() {
			o.triggerFastRefresh()
		}
	})
	sendStartMs := time.Now().UnixMilli()
	if err := sendOrcaTerminalInputWithOpts(ctx, exePath, sid, text, enter, interrupt, raw, o.isLikelyWorking(), immediate, subAgent); err != nil {
		specTimer.Stop()
		o.mu.Lock()
		o.hotPollUntil = time.Time{}
		o.fastPollUntil = time.Time{}
		o.mu.Unlock()
		return err
	}
	specTimer.Stop()
	trimText := strings.TrimSpace(text)
	if interrupt || (raw && text == "\x1b") {
		o.markCancelRequested()
	} else if enter && !raw && !interrupt && trimText != "" && !strings.HasPrefix(trimText, "/") {
		o.mu.Lock()
		o.steerPending = true
		o.steerSentAtMs = sendStartMs
		o.steerSentText = trimText
		o.steerGraceUntil = time.Now().Add(18 * time.Second)
		o.lastStateWorking = true
		o.cancelRequestedAt = time.Time{}
		o.mu.Unlock()
	}
	o.triggerFastRefresh()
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
	cleaned := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil && resolved != "" {
		cleaned = filepath.Clean(resolved)
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.ToLower(cleaned)
	}
	return cleaned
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

type orcaWtEntry struct {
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

var (
	orcaAliveMu           sync.Mutex
	orcaAliveAt           time.Time
	orcaAliveExe          string
	orcaWorktreeCacheMu   sync.Mutex
	orcaWorktreeCacheAt   time.Time
	orcaWorktreeCacheExe  string
	orcaWorktreeCacheList []orcaWtEntry
)

func markOrcaAlive(exePath string) {
	if exePath == "" {
		return
	}
	orcaAliveMu.Lock()
	orcaAliveExe = exePath
	orcaAliveAt = time.Now()
	orcaAliveMu.Unlock()
}

func isOrcaRecentlyAlive(exePath string, maxAge time.Duration) bool {
	if exePath == "" || maxAge <= 0 {
		return false
	}
	orcaAliveMu.Lock()
	ok := orcaAliveExe == exePath && !orcaAliveAt.IsZero() && time.Since(orcaAliveAt) <= maxAge
	orcaAliveMu.Unlock()
	if ok {
		return true
	}
	orcaAgentCacheMu.Lock()
	ok = orcaAgentCacheExe == exePath && !orcaAgentCacheAt.IsZero() && time.Since(orcaAgentCacheAt) <= maxAge
	orcaAgentCacheMu.Unlock()
	return ok
}

func stripUTF8BOM(b []byte) []byte {
	return bytes.TrimPrefix(bytes.TrimSpace(b), []byte{0xEF, 0xBB, 0xBF})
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

	var wts []orcaWtEntry
	orcaWorktreeCacheMu.Lock()
	if orcaWorktreeCacheExe == exePath && !orcaWorktreeCacheAt.IsZero() && time.Since(orcaWorktreeCacheAt) <= 60*time.Second && len(orcaWorktreeCacheList) > 0 {
		wts = append([]orcaWtEntry(nil), orcaWorktreeCacheList...)
	}
	orcaWorktreeCacheMu.Unlock()

	// Prefer `orca worktree ps --limit 30 --json` because it includes BOTH git worktrees AND folder-workspaces (`folder:...`),
	// along with `isActive` and canonical `address.worktree` selectors!
	if len(wts) == 0 {
		psCtx, psCancel := context.WithTimeout(ctx, 12*time.Second)
		raw, _, err := runCmdSplitOutput(psCtx, "", "", exePath, "worktree", "ps", "--limit", "30", "--json")
		psCancel()
		if err == nil {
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
			if json.Unmarshal(stripUTF8BOM(raw), &psResp) == nil {
				markOrcaAlive(exePath)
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
					wts = append(wts, orcaWtEntry{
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
	}
	// Fallback to `orca worktree list --json` on older Orca versions
	if len(wts) == 0 && ctx.Err() == nil {
		lsCtx, lsCancel := context.WithTimeout(ctx, 8*time.Second)
		raw, _, err := runCmdSplitOutput(lsCtx, "", "", exePath, "worktree", "list", "--json")
		lsCancel()
		if err == nil {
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
			if json.Unmarshal(stripUTF8BOM(raw), &resp) == nil {
				markOrcaAlive(exePath)
				for _, w := range resp.Result.Worktrees {
					if w.ID == "" {
						continue
					}
					lbl := w.DisplayName
					if lbl == "" && w.Path != "" {
						lbl = filepath.Base(w.Path)
					}
					wts = append(wts, orcaWtEntry{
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
	if len(wts) > 0 {
		orcaWorktreeCacheMu.Lock()
		orcaWorktreeCacheExe = exePath
		orcaWorktreeCacheAt = time.Now()
		orcaWorktreeCacheList = append([]orcaWtEntry(nil), wts...)
		orcaWorktreeCacheMu.Unlock()
	}

	isGitRepo := func(dir string) bool {
		if strings.TrimSpace(dir) == "" {
			return false
		}
		_, err := os.Stat(filepath.Join(dir, ".git"))
		return err == nil
	}
	wtRank := func(w orcaWtEntry) int {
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
		var best *orcaWtEntry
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
	var bestWT *orcaWtEntry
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

	// 1d. For non-code tasks without a chosen repo, NEVER hijack an unrelated active project workspace
	// (such as another code repo the user happens to be viewing in Orca). Fall through to Step 2 so the
	// task stays cleanly isolated in its own StarHelm folder workspace.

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
	cCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, _, err := runCmdSplitOutput(cCtx, "", "", exePath, "agent", "installed", "--json")
	if err != nil {
		return "claude"
	}
	raw = bytes.TrimPrefix(bytes.TrimSpace(raw), []byte{0xEF, 0xBB, 0xBF})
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
// Skips the CLI round-trip when Orca already responded cleanly within the last 30s (e.g. active parallel tasks).
func ensureOrcaRunning(ctx context.Context, exePath string) {
	if isOrcaRecentlyAlive(exePath, 30*time.Second) {
		return
	}
	sCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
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
		if json.Unmarshal(stripUTF8BOM(raw), &st) == nil && st.Result.App.Running && st.Result.Runtime.Reachable {
			markOrcaAlive(exePath)
			return
		}
	}
	oCtx, oCancel := context.WithTimeout(ctx, 10*time.Second)
	_, _, _ = runCmdSplitOutputVisibleDesktop(oCtx, "", "", resolveOrcaCLIPath(exePath), "open")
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
	agentID := strings.TrimSpace(spec.SubAgent)
	if agentID == "" {
		agentID = strings.TrimSpace(defaultAgent)
	}
	if agentID == "" {
		agentID = "claude"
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
		args = append(args, "--agent", agentID)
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

func isOrcaPaneAlreadyLiveErr(detail string) bool {
	return strings.Contains(strings.ToLower(detail), "agent_launch_pane_already_live")
}

func quoteOrcaShellArg(s string) string {
	return quoteOrcaShellArgForOS(s, runtime.GOOS)
}

func quoteOrcaShellArgForOS(s, goos string) string {
	// Strip CR/LF (and NUL) so no shell can execute injected command lines.
	s = strings.NewReplacer("\x00", "", "\r", " ", "\n", " ").Replace(s)
	s = strings.TrimSpace(s)
	if s == "" {
		return `""`
	}
	needsQuote := strings.ContainsAny(s, " \t\"'&|<>^()%;`$!{}*?") || (goos != "windows" && strings.ContainsRune(s, '\\'))
	if !needsQuote {
		return s
	}
	if goos != "windows" {
		// POSIX single-quoting prevents $, `, !, \, ", ;, glob, and brace expansion.
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	// Windows cmd.exe + CRT argv double-quoting: escape backslashes before quotes/end, escape " and %.
	var sb strings.Builder
	sb.WriteByte('"')
	bsCount := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' {
			bsCount++
			continue
		}
		if c == '"' {
			for j := 0; j < bsCount*2+1; j++ {
				sb.WriteByte('\\')
			}
			bsCount = 0
			sb.WriteByte('"')
			continue
		}
		for j := 0; j < bsCount; j++ {
			sb.WriteByte('\\')
		}
		bsCount = 0
		if c == '%' {
			sb.WriteString("%%")
		} else {
			sb.WriteByte(c)
		}
	}
	for j := 0; j < bsCount*2; j++ {
		sb.WriteByte('\\')
	}
	sb.WriteByte('"')
	return sb.String()
}

func sanitizeCodexEffort(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var sb strings.Builder
	sb.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			sb.WriteByte(c)
		}
	}
	return sb.String()
}

func buildOrcaTerminalFallbackCommand(agentID string, spec RunSpec) string {
	aid := strings.ToLower(strings.TrimSpace(agentID))
	mode := spec.PermissionMode
	if mode == "" {
		mode = domain.PermAutonomousLocal
	}
	sb := strings.ToLower(strings.TrimSpace(spec.Sandbox))
	var parts []string
	switch aid {
	case "antigravity", "agy":
		parts = append(parts, "agy")
		if m := strings.TrimSpace(spec.Model); m != "" {
			parts = append(parts, "--model", quoteOrcaShellArg(m))
		}
		if ef := strings.TrimSpace(spec.Effort); ef != "" {
			parts = append(parts, "--effort", quoteOrcaShellArg(ef))
		}
		if dirHasFiles(spec.AttachDir) {
			parts = append(parts, "--add-dir", quoteOrcaShellArg(filepath.Clean(spec.AttachDir)))
		}
		if mode == domain.PermReadOnly {
			parts = append(parts, "--mode", "plan")
		}
		parts = append(parts, "--dangerously-skip-permissions")
	case "claude":
		parts = append(parts, "claude")
		if m := strings.TrimSpace(spec.Model); m != "" {
			parts = append(parts, "--model", quoteOrcaShellArg(m))
		}
		if ef := strings.TrimSpace(spec.Effort); ef != "" {
			parts = append(parts, "--effort", quoteOrcaShellArg(ef))
		}
		if dirHasFiles(spec.AttachDir) {
			parts = append(parts, "--add-dir", quoteOrcaShellArg(filepath.Clean(spec.AttachDir)))
		}
		if mode == domain.PermReadOnly {
			parts = append(parts, "--permission-mode", "plan")
		}
		parts = append(parts, "--dangerously-skip-permissions")
	case "codex":
		parts = append(parts, "codex")
		if m := strings.TrimSpace(spec.Model); m != "" {
			parts = append(parts, "-m", quoteOrcaShellArg(m))
		}
		if cleanEf := sanitizeCodexEffort(spec.Effort); cleanEf != "" {
			parts = append(parts, "-c", quoteOrcaShellArg(fmt.Sprintf(`model_reasoning_effort="%s"`, cleanEf)))
		}
		if dirHasFiles(spec.AttachDir) {
			parts = append(parts, "--add-dir", quoteOrcaShellArg(filepath.Clean(spec.AttachDir)))
		}
		switch mode {
		case domain.PermReadOnly:
			parts = append(parts, "-a", "never", "-s", "read-only")
		case domain.PermEditable:
			parts = append(parts, "-a", "never", "-s", "workspace-write")
		default:
			if sb == "off" {
				parts = append(parts, "-a", "never", "-s", "danger-full-access")
			} else {
				parts = append(parts, "-a", "never", "-s", "workspace-write")
			}
		}
	case "cursor":
		parts = append(parts, "cursor-agent")
		if m := strings.TrimSpace(spec.Model); m != "" {
			parts = append(parts, "--model", quoteOrcaShellArg(m))
		}
		if dirHasFiles(spec.AttachDir) {
			parts = append(parts, "--add-dir", quoteOrcaShellArg(filepath.Clean(spec.AttachDir)))
		}
		switch mode {
		case domain.PermReadOnly:
			parts = append(parts, "--mode", "ask", "--approve-mcps", "--trust")
		default: // PermEditable, PermAutonomousLocal
			parts = append(parts, "--force", "--approve-mcps", "--trust")
		}
		if sb == "on" {
			parts = append(parts, "--sandbox", "enabled")
		} else if sb == "off" {
			parts = append(parts, "--sandbox", "disabled")
		}
	case "gemini":
		parts = append(parts, "gemini")
		if m := strings.TrimSpace(spec.Model); m != "" {
			parts = append(parts, "--model", quoteOrcaShellArg(m))
		}
	default:
		if aid != "" {
			parts = append(parts, quoteOrcaShellArg(aid))
		} else {
			parts = append(parts, "claude")
		}
	}
	return strings.Join(parts, " ")
}

func buildOrcaTerminalFallbackArgs(target orcaLaunchTarget, agentID string, spec RunSpec) []string {
	args := []string{"terminal", "create"}
	sel := strings.TrimSpace(target.WorktreeSelector)
	if sel == "" {
		if rp := strings.TrimSpace(spec.RepoPath); rp != "" {
			sel = "path:" + rp
		} else if wd := strings.TrimSpace(spec.WorkDir); wd != "" {
			sel = "path:" + wd
		}
	}
	if sel != "" {
		args = append(args, "--worktree", sel)
	}
	if runtime.GOOS == "windows" {
		args = append(args, "--shell", "cmd.exe")
	}
	if shortTitle := truncateLine(strings.TrimSpace(spec.TaskTitle), 48); shortTitle != "" {
		args = append(args, "--title", shortTitle)
	}
	args = append(args, "--command", buildOrcaTerminalFallbackCommand(agentID, spec), "--focus", "--keep-open", "--json")
	return args
}

func screenLooksLikeAgentTUIReady(lines []string) bool {
	for _, raw := range lines {
		plain := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(raw, ""))
		if plain == "" {
			continue
		}
		low := strings.ToLower(plain)
		if strings.Contains(low, "? for shortcuts") ||
			strings.Contains(low, "shift+tab") ||
			strings.Contains(low, "bypass permissions") ||
			strings.Contains(low, "antigravity cli") ||
			strings.Contains(low, "claude code") ||
			strings.Contains(low, "openai codex") ||
			strings.HasPrefix(plain, "❯") ||
			strings.HasPrefix(plain, "›") ||
			strings.HasPrefix(low, "> auto mode") ||
			strings.Contains(plain, "──────────") {
			return true
		}
	}
	return false
}

// waitOrcaFallbackTUIReady guards `orca terminal create --command <agent>` against `tui-idle` returning early
// while cmd.exe/shell is still starting the CLI process before the agent TUI draws its prompt.
func waitOrcaFallbackTUIReady(ctx context.Context, exePath, termID string) {
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return
		}
		rCtx, rCancel := context.WithTimeout(ctx, 2500*time.Millisecond)
		raw, _, _ := runCmdSplitOutput(rCtx, "", "", exePath, "terminal", "read", "--terminal", termID, "--screen", "--json")
		rCancel()
		if resp, ok := parseOrcaTerminalReadResp(raw); ok && screenLooksLikeAgentTUIReady(resp.Result.Terminal.Tail) {
			return
		}
		t := time.NewTimer(350 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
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
	clean := stripUTF8BOM(raw)
	info.TerminalHandle = extractOrcaTerminalHandle(clean)
	var parsed map[string]any
	if json.Unmarshal(clean, &parsed) != nil {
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
		// `orca terminal create --json` puts metadata under `result.terminal`
		if termObj, ok := res["terminal"].(map[string]any); ok {
			if wtID, ok := termObj["worktreeId"].(string); ok && wtID != "" && info.WorktreeID == "" {
				info.WorktreeID = wtID
			}
			if wp, ok := termObj["worktreePath"].(string); ok && wp != "" && info.WorktreePath == "" {
				info.WorktreePath = wp
			}
			tabID, _ := termObj["tabId"].(string)
			leafID, _ := termObj["leafId"].(string)
			if tabID != "" && leafID != "" && info.PaneKey == "" {
				info.PaneKey = tabID + ":" + leafID
			}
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

func (o *orcaSession) isAborted() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.aborted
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

	// Re-attach directly to an existing Orca session when recovering after restart/reboot, unshelve, or sending rework/follow-up.
	existingSID := strings.TrimSpace(o.spec.ResumeSessionID)
	hasOrcaResumeTarget := existingSID != "" ||
		strings.TrimSpace(o.spec.OrcaResumeCmd) != "" ||
		strings.TrimSpace(o.spec.OrcaSessionID) != "" ||
		strings.TrimSpace(o.spec.OrcaPaneKey) != ""
	if hasOrcaResumeTarget {
		rp := strings.TrimSpace(o.spec.ResumePrompt)
		reattachNoPrompt := rp == ""
		if strings.HasPrefix(existingSID, "orca_session_id:") {
			if rp != "" {
				if !o.isStopped() {
					o.emit(AgentEvent{Kind: EventFailed, Error: "该 Orca Chat 会话暂不支持自动续发指令，请直接在 Orca 中继续对话"})
				}
				return
			}
			o.mu.Lock()
			o.sessionID = existingSID
			o.mu.Unlock()
			chatInfo := orcaLaunchInfo{OrcaSessionID: strings.TrimPrefix(existingSID, "orca_session_id:")}
			baseChat := o.queryOrcaAgentState(chatInfo)
			emitStep("SYSTEM", "已重连 Orca 桌面端对话会话："+existingSID)
			o.watchOrcaAgent(chatInfo, baseChat.UpdatedAt, baseChat.LastAssistantMessage, reattachNoPrompt, emitStep)
			return
		}
		// Automatically rebind rotated terminal handle or reopen closed conversation after PC reboot!
		o.mu.Lock()
		runPermMode := o.spec.PermissionMode
		runSandbox := o.spec.Sandbox
		o.mu.Unlock()
		rec := ResolveOrRecoverOrcaSession(o.ctx, o.spec.ExecutablePath, OrcaRecoveryRequest{
			TaskID:         o.spec.TaskID,
			SessionID:      existingSID,
			TaskTitle:      o.spec.TaskTitle,
			RepoPath:       o.spec.RepoPath,
			WorkspacePath:  o.spec.WorkDir,
			OrcaPaneKey:    o.spec.OrcaPaneKey,
			OrcaSessionID:  o.spec.OrcaSessionID,
			OrcaWorktreeID: o.spec.OrcaWorktreeID,
			OrcaResumeCmd:  o.spec.OrcaResumeCmd,
			PermissionMode: runPermMode,
			Sandbox:        runSandbox,
			AllowReopen:    true,
			UsedHandles:    o.spec.UsedHandles,
		})
		if o.isStopped() {
			if o.isAborted() && rec.Reopened && strings.TrimSpace(rec.SessionID) != "" {
				EvictOrcaRecentReopen(o.spec.TaskID)
				cCtx, cCancel := context.WithTimeout(context.Background(), 4*time.Second)
				CloseDesktopSession(cCtx, domain.StationOrca, o.spec.ExecutablePath, OrcaRecoveryRequest{
					TaskID:      o.spec.TaskID,
					SessionID:   rec.SessionID,
					OrcaPaneKey: rec.OrcaPaneKey,
					ExactOnly:   true,
					BypassCache: true,
				})
				cCancel()
			}
			return
		}
		if !rec.Found || strings.TrimSpace(rec.SessionID) == "" {
			if !o.isStopped() {
				o.emit(AgentEvent{Kind: EventFailed, Error: "Orca 原终端已关闭且暂未能自动恢复，后台将继续尝试恢复连接（也可点击「打开桌面端」手动检查）"})
			}
			return
		}
		existingSID = rec.SessionID
		o.mu.Lock()
		o.sessionID = existingSID
		o.mu.Unlock()
		if rec.Reopened {
			emitStep("SYSTEM", "原 Orca 终端已关闭，已自动从历史对话找回并重新打开终端："+existingSID)
		} else if rec.Rebound {
			emitStep("SYSTEM", "检测到重启后终端句柄更新，已自动重新绑定 Orca 终端："+existingSID)
		} else {
			emitStep("SYSTEM", "已重连 Orca 桌面端会话终端："+existingSID)
		}
		pk := rec.OrcaPaneKey
		wtID := rec.OrcaWorktreeID
		if pk == "" || wtID == "" {
			rpk, rwt := resolveOrcaTerminalMeta(o.ctx, o.spec.ExecutablePath, existingSID)
			if pk == "" {
				pk = rpk
			}
			if wtID == "" {
				wtID = rwt
			}
		}
		if rec.Rebound || rec.Reopened || pk != "" || wtID != "" || rec.OrcaSessionID != "" || rec.OrcaResumeCmd != "" {
			o.emit(AgentEvent{
				Kind:           EventSessionID,
				SessionID:      existingSID,
				OrcaPaneKey:    pk,
				OrcaSessionID:  rec.OrcaSessionID,
				OrcaWorktreeID: wtID,
				OrcaResumeCmd:  rec.OrcaResumeCmd,
				Reopened:       rec.Reopened,
			})
		}
		// If Stage-2 reopened a closed terminal with no new prompt to send, the CLI boots idle at the prompt:
		// pause cleanly instead of watching an idle tab and falsely promoting to StatusReview!
		if rec.Reopened && rp == "" {
			if !o.isStopped() {
				o.emit(AgentEvent{
					Kind:    EventPaused,
					Phase:   "终端已自动恢复，待继续",
					Summary: "已自动在 Orca 中重新打开原会话终端，可随时继续执行。",
				})
			}
			return
		}
		info := orcaLaunchInfo{TerminalHandle: existingSID, PaneKey: pk, WorktreeID: wtID, OrcaSessionID: rec.OrcaSessionID}
		if rp != "" && rec.Reopened {
			wCtx, wCancel := context.WithTimeout(o.ctx, 12*time.Second)
			_, _, _ = runCmdSplitOutput(wCtx, "", "", o.spec.ExecutablePath, "terminal", "wait", "--terminal", existingSID, "--for", "tui-idle", "--timeout-ms", "10000", "--json")
			wCancel()
		}
		// Capture pre-send baseline AFTER tui-idle wait so restored previous turn timestamps/messages never bypass steer grace!
		baseSt := o.queryOrcaAgentState(info)
		baseUpdatedAt := baseSt.UpdatedAt
		if rp != "" && (!baseSt.Found || baseUpdatedAt == 0) {
			baseUpdatedAt = time.Now().UnixMilli()
		}
		o.mu.Lock()
		o.lastObsUpdatedAt = baseUpdatedAt
		o.lastObsMsg = baseSt.LastAssistantMessage
		o.mu.Unlock()
		if rp != "" {
			var sendErr error
			maxAttempts := 1
			if rec.Reopened {
				maxAttempts = 3
			}
			for attempt := 1; attempt <= maxAttempts; attempt++ {
				sCtx, sCancel := context.WithTimeout(o.ctx, 10*time.Second)
				sendErr = o.SendInput(sCtx, rp)
				sCancel()
				if sendErr == nil || o.isStopped() || attempt == maxAttempts {
					break
				}
				wait := time.Duration(attempt) * 1200 * time.Millisecond
				t := time.NewTimer(wait)
				select {
				case <-o.ctx.Done():
					t.Stop()
					return
				case <-t.C:
				}
			}
			if sendErr != nil {
				if !o.isStopped() {
					o.emit(AgentEvent{Kind: EventFailed, Error: "Orca 原终端已不可达，无法续发指令：" + sendErr.Error()})
				}
				return
			}
			// Clear steerPending armed by SendInput since watchTerminal already receives baseUpdatedAt baseline directly!
			o.mu.Lock()
			o.steerPending = false
			o.mu.Unlock()
		} else if !o.spec.RecentInputAt.IsZero() && time.Since(o.spec.RecentInputAt) < 15*time.Second {
			// Immediately reattaching after SendTerminalInput on a review/paused Orca terminal:
			// arm a bounded grace window so stale pre-input "done" state never prematurely bounces the task back to StatusReview,
			// and anchor baseUpdatedAt <= RecentInputAt so even a sub-second reply is still detected as fastAdvanced.
			sentMs := o.spec.RecentInputAt.UnixMilli()
			if baseUpdatedAt == 0 || baseUpdatedAt > sentMs {
				baseUpdatedAt = sentMs
			}
			o.mu.Lock()
			o.steerGraceUntil = time.Now().Add(12 * time.Second)
			o.mu.Unlock()
			o.triggerFastRefresh()
		}
		o.watchTerminal(existingSID, info, baseUpdatedAt, baseSt.LastAssistantMessage, reattachNoPrompt, rp != "", emitStep)
		return
	}

	EvictOrcaRecentReopen(o.spec.TaskID)
	emitStep("TOOL", "Orca · 检查桌面端运行状态并定位工作区")
	cleanPrompt := strings.TrimSpace(o.spec.Prompt)
	promptArg := ""
	var tempPromptFile string
	// Pass concise single-paragraph prompts directly so Orca shows the natural user prompt & clean conversation title;
	// route long or heavily multi-line prompts through starhelm-prompt.md so ConPTY paste never stalls `--wait-submit`.
	if len([]rune(cleanPrompt)) <= 800 && strings.Count(cleanPrompt, "\n") <= 8 {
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

	// Use a dedicated prep timeout (25s) so slow `orca status` / `worktree ps` under heavy CPU load can NEVER
	// burn through the launch command's own deadline and cause `cmd.Start(): context deadline exceeded`!
	prepCtx, prepCancel := context.WithTimeout(o.ctx, 25*time.Second)
	o.mu.Lock()
	spec := o.spec
	o.mu.Unlock()
	if o.isStopped() {
		prepCancel()
		return
	}
	ensureOrcaRunning(prepCtx, spec.ExecutablePath)
	if o.isStopped() {
		prepCancel()
		return
	}
	var defaultAgent string
	var target orcaLaunchTarget
	explicitAgent := strings.TrimSpace(spec.SubAgent)
	if explicitAgent != "" {
		defaultAgent = explicitAgent
		target = resolveOrcaDesktopTarget(prepCtx, spec.ExecutablePath, spec)
	} else {
		var prepWG sync.WaitGroup
		prepWG.Add(2)
		go func() {
			defer prepWG.Done()
			defaultAgent = resolveDefaultOrcaAgent(prepCtx, spec.ExecutablePath)
		}()
		go func() {
			defer prepWG.Done()
			target = resolveOrcaDesktopTarget(prepCtx, spec.ExecutablePath, spec)
		}()
		prepWG.Wait()
	}
	prepCancel()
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
	launchDesc := "Orca · 启动智能体 " + defaultAgent
	if m := strings.TrimSpace(spec.Model); m != "" {
		launchDesc += "（模型：" + m
		if ef := strings.TrimSpace(spec.Effort); ef != "" {
			launchDesc += " · 推理：" + ef
		}
		launchDesc += "）"
	}
	emitStep("TOOL", launchDesc)
	launchCtx, launchCancel := context.WithTimeout(o.ctx, 60*time.Second)
	defer launchCancel()
	out, errOut, err := sysutil.RunHiddenProcess(launchCtx, spec.ExecutablePath, args, spec.WorkDir, nil, "")
	if len(out) > 512*1024 {
		out = out[:512*1024]
	}
	if len(errOut) > 128*1024 {
		errOut = errOut[:128*1024]
	}
	if o.isStopped() {
		return
	}
	info := extractOrcaLaunchInfo(out)
	usedTerminalCreateFallback := false
	// Even if the CLI wrapper returned a non-zero exit / teardown timeout after Orca already printed a valid
	// `"ok": true` terminal handle or session ID to stdout, accept the launched session instead of orphaning it!
	if err != nil && info.TerminalHandle == "" && info.OrcaSessionID == "" {
		detail := formatCmdErrDetail(out, errOut)
		// When Orca refuses `agent launch` because the workspace's default/first terminal pane already has a live
		// process (e.g., `orca repo add` just auto-opened a default agent tab or another task is running in the same
		// folder workspace), open a dedicated new terminal tab via `orca terminal create` instead of failing!
		if isOrcaPaneAlreadyLiveErr(detail) && !isOrcaChatSurfaceRequested(spec.CustomArgs) {
			effectiveAgent := strings.TrimSpace(spec.SubAgent)
			if effectiveAgent == "" {
				effectiveAgent = strings.TrimSpace(defaultAgent)
			}
			if effectiveAgent == "" {
				effectiveAgent = "claude"
			}
			emitStep("TOOL", fmt.Sprintf("Orca · 工作区默认终端已被占用，自动新建独立标签页启动 %s", effectiveAgent))
			fbArgs := buildOrcaTerminalFallbackArgs(target, effectiveAgent, spec)
			fbCtx, fbCancel := context.WithTimeout(o.ctx, 45*time.Second)
			fbOut, fbErrOut, fbErr := sysutil.RunHiddenProcess(fbCtx, spec.ExecutablePath, fbArgs, spec.WorkDir, nil, "")
			fbCancel()
			invalidateOrcaListCaches()
			if o.isStopped() {
				return
			}
			if len(fbOut) > 512*1024 {
				fbOut = fbOut[:512*1024]
			}
			if len(fbErrOut) > 128*1024 {
				fbErrOut = fbErrOut[:128*1024]
			}
			fbInfo := extractOrcaLaunchInfo(fbOut)
			if fbInfo.TerminalHandle != "" {
				out, errOut, err = fbOut, fbErrOut, nil
				info = fbInfo
				usedTerminalCreateFallback = true
			} else {
				if fbDetail := formatCmdErrDetail(fbOut, fbErrOut); fbDetail != "" {
					detail = fbDetail
				}
				if fbErr != nil {
					err = fbErr
				}
			}
		}
		if err != nil && info.TerminalHandle == "" && info.OrcaSessionID == "" {
			o.emit(AgentEvent{Kind: EventFailed, Error: fmt.Sprintf("Orca 启动失败: %s (%v)", truncateLine(detail, 220), err)})
			return
		}
	}
	if info.TerminalHandle != "" || info.OrcaSessionID != "" {
		markOrcaAlive(spec.ExecutablePath)
	}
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
		if info.PaneKey == "" || info.WorktreeID == "" {
			pk, wtID := resolveOrcaTerminalMeta(o.ctx, spec.ExecutablePath, termID)
			if pk != "" && info.PaneKey == "" {
				info.PaneKey = pk
			}
			if wtID != "" && info.WorktreeID == "" {
				info.WorktreeID = wtID
			}
		}
		o.emit(AgentEvent{
			Kind:           EventSessionID,
			SessionID:      termID,
			OrcaPaneKey:    info.PaneKey,
			OrcaSessionID:  info.OrcaSessionID,
			OrcaWorktreeID: info.WorktreeID,
			WorkspacePath:  info.WorktreePath,
			BranchName:     info.BranchName,
		})
		// Run cosmetic tab rename / focus asynchronously so we don't add ~600ms serial latency before waiting for TUI idle!
		go func(exe, tid, title string) {
			if title != "" {
				shortTitle := truncateLine(title, 48)
				rCtx, rCancel := context.WithTimeout(o.ctx, 4*time.Second)
				_, _, _ = runCmdSplitOutput(rCtx, "", "", exe, "terminal", "rename", "--terminal", tid, "--title", shortTitle)
				rCancel()
				pCtx, pCancel := context.WithTimeout(o.ctx, 4*time.Second)
				_, _, _ = runCmdSplitOutput(pCtx, "", "", exe, "terminal", "set-pane-title", "--terminal", tid, "--title", shortTitle)
				pCancel()
			}
			swCtx, swCancel := context.WithTimeout(o.ctx, 4*time.Second)
			_, _, _ = runCmdSplitOutput(swCtx, "", "", exe, "terminal", "switch", "--terminal", tid)
			swCancel()
		}(spec.ExecutablePath, termID, strings.TrimSpace(spec.TaskTitle))

		// Deliver initial prompt via simulated real typing (bracketed-paste + Enter) after waiting for TUI idle!
		if launchPromptArg == "" && promptArg != "" {
			emitStep("TOOL", "Orca · 等待智能体界面就绪并模拟真实输入")
			wCtx, wCancel := context.WithTimeout(o.ctx, 25*time.Second)
			_, _, _ = runCmdSplitOutput(wCtx, "", "", spec.ExecutablePath, "terminal", "wait", "--terminal", termID, "--for", "tui-idle", "--timeout-ms", "22000", "--json")
			wCancel()
			if o.isStopped() {
				return
			}
			if usedTerminalCreateFallback {
				waitOrcaFallbackTUIReady(o.ctx, spec.ExecutablePath, termID)
				if o.isStopped() {
					return
				}
			}
			// Let any startup OSC 7501 / DA terminal handshake replies settle and clear leaked input-box
			// control noise (e.g. "]7501;?:states=idle,working,...") before pasting the initial prompt.
			clearOrcaInitialInputNoise(o.ctx, spec.ExecutablePath, termID)
			if o.isStopped() {
				return
			}
			launchStartMs = time.Now().UnixMilli()
			sendPrompt := func() error {
				sCtx, sCancel := context.WithTimeout(o.ctx, 25*time.Second)
				defer sCancel()
				_, noWS := orcaNoWaitSubmitExes.Load(spec.ExecutablePath)
				args := []string{"terminal", "send", "--terminal", termID, "--text", promptArg, "--enter"}
				if !noWS {
					args = append(args, "--wait-submit", "8")
				}
				args = append(args, "--json")
				sOut, sErrOut, sErr := runCmdSplitOutput(sCtx, "", "", spec.ExecutablePath, args...)
				sRec := parseOrcaTerminalSendResp(sOut)
				if sErr == nil && sRec.hasJSON && sRec.explicitFail {
					sErr = errors.New(sRec.errMsg)
				}
				if sErr != nil && !noWS {
					sDetail := formatCmdErrDetail(sOut, sErrOut)
					if sDetail == "" && sRec.errMsg != "" {
						sDetail = sRec.errMsg
					}
					if isOrcaUnknownFlagErr(sDetail, "wait-submit") {
						orcaNoWaitSubmitExes.Store(spec.ExecutablePath, true)
						sOut, sErrOut, sErr = runCmdSplitOutput(sCtx, "", "", spec.ExecutablePath, "terminal", "send", "--terminal", termID, "--text", promptArg, "--enter", "--json")
						sRec = parseOrcaTerminalSendResp(sOut)
						if sErr == nil && sRec.hasJSON && sRec.explicitFail {
							sErr = errors.New(sRec.errMsg)
						}
					} else if isOrcaWaitSubmitUnsupportedErr(sDetail) {
						sOut, sErrOut, sErr = runCmdSplitOutput(sCtx, "", "", spec.ExecutablePath, "terminal", "send", "--terminal", termID, "--text", promptArg, "--enter", "--json")
						sRec = parseOrcaTerminalSendResp(sOut)
						if sErr == nil && sRec.hasJSON && sRec.explicitFail {
							sErr = errors.New(sRec.errMsg)
						}
					}
				}
				if sErr != nil {
					detail := truncateLine(formatCmdErrDetail(sOut, sErrOut), 180)
					if detail != "" {
						return fmt.Errorf("%s (%v)", detail, sErr)
					}
					return sErr
				}
				return nil
			}
			if sErr := sendPrompt(); sErr != nil && !o.isStopped() {
				// Before blindly pasting a duplicate prompt or failing the task, verify whether Orca/CLI
				// ALREADY accepted the prompt (`--wait-submit` can time out on busy ConPTY right as the agent starts!).
				select {
				case <-o.ctx.Done():
					return
				case <-time.After(1500 * time.Millisecond):
				}
				accepted, dirtyInput := verifyOrcaPromptAccepted(o.ctx, spec.ExecutablePath, termID, info, launchStartMs)
				if accepted {
					emitStep("TOOL", "Orca · 任务内容已送达并开始执行，直接进入实时追踪")
				} else if dirtyInput {
					// Prompt text is already inside the input box: press Enter only instead of pasting a duplicate!
					eCtx, eCancel := context.WithTimeout(o.ctx, 8*time.Second)
					_, _, eErr := runCmdSplitOutput(eCtx, "", "", spec.ExecutablePath, "terminal", "send", "--terminal", termID, "--text", "\r", "--json")
					eCancel()
					if eErr != nil && !o.isStopped() {
						time.Sleep(1500 * time.Millisecond)
						if ok2, _ := verifyOrcaPromptAccepted(o.ctx, spec.ExecutablePath, termID, info, launchStartMs); !ok2 {
							o.emit(AgentEvent{Kind: EventFailed, Error: "向 Orca 终端发送任务内容失败：" + sErr.Error()})
							return
						}
					}
				} else {
					if sErr2 := sendPrompt(); sErr2 != nil && !o.isStopped() {
						time.Sleep(1500 * time.Millisecond)
						if ok2, _ := verifyOrcaPromptAccepted(o.ctx, spec.ExecutablePath, termID, info, launchStartMs); !ok2 {
							o.emit(AgentEvent{Kind: EventFailed, Error: "向 Orca 终端发送任务内容失败：" + sErr2.Error()})
							return
						}
						emitStep("TOOL", "Orca · 重试发送确认任务已启动，继续实时追踪")
					}
				}
			}
			o.triggerFastRefresh()
		}

		emitStep("SYSTEM", fmt.Sprintf("Orca 桌面端已打开可见会话（工作区：%s · 引擎：%s · 终端：%s），可随时切到 Orca 继续对话", target.DisplayWorkspace, defaultAgent, termID))
		if strings.TrimSpace(promptArg) != "" {
			emitStep("USER", truncateMarkdown(strings.TrimSpace(promptArg), 4000))
		}
		// Freshly launched session: skip initial `--cursor` raw stream backfill so startup logo/prompt redraw
		// fragments never pollute frame 1; live `--screen` polling owns the viewport cleanly from line 1.
		o.watchTerminal(termID, info, launchStartMs, "", false, true, emitStep)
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
		emitStep("SYSTEM", fmt.Sprintf("Orca 桌面端已打开可见对话（工作区：%s · 会话：%s），可直接在 Orca 客户端查看/继续对话", target.DisplayWorkspace, info.OrcaSessionID))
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

type orcaAgentListEntry struct {
	OrcaSessionID        string `json:"orcaSessionId"`
	Kind                 string `json:"kind"`
	Agent                string `json:"agent"`
	State                string `json:"state"`
	WorktreeID           string `json:"worktreeId"`
	Workspace            string `json:"workspace"`
	PaneKey              string `json:"paneKey"`
	Title                string `json:"title"`
	LastAssistantMessage string `json:"lastAssistantMessage"`
	UpdatedAt            int64  `json:"updatedAt"`
}

type orcaTerminalListEntry struct {
	Handle          string `json:"handle"`
	TabID           string `json:"tabId"`
	LeafID          string `json:"leafId"`
	RecordedPaneKey string `json:"recordedPaneKey"`
	WorktreeID      string `json:"worktreeId"`
	WorktreePath    string `json:"worktreePath"`
	Title           string `json:"title"`
}

func (e orcaTerminalListEntry) paneKey() string {
	if e.RecordedPaneKey != "" && (e.TabID == "" || strings.HasPrefix(e.TabID, "pty:")) {
		return e.RecordedPaneKey
	}
	if e.TabID != "" && e.LeafID != "" {
		return e.TabID + ":" + e.LeafID
	}
	return e.RecordedPaneKey
}

var (
	orcaTermCacheMu       sync.Mutex
	orcaTermCacheAt       time.Time
	orcaTermCacheExe      string
	orcaTermCacheItems    []orcaTerminalListEntry
	orcaTermCacheFlight   chan struct{}
	orcaTermCacheFlightAt time.Time
)

// ResolveDesktopStationPath returns a fast (<1ms, zero subprocess) executable path for Orca or T3 Code
// so startup session recovery can run in parallel with full CLI probing.
func ResolveDesktopStationPath(stationID domain.StationID) string {
	switch stationID {
	case domain.StationOrca:
		lookCands := []string{"orca"}
		if runtime.GOOS == "windows" {
			lookCands = []string{"orca.exe", "orca"}
		}
		for _, cand := range lookCands {
			if lp, err := exec.LookPath(cand); err == nil && lp != "" {
				return resolveOrcaCLIPath(lp)
			}
		}
		var absCands []string
		if runtime.GOOS == "windows" {
			if local := os.Getenv("LOCALAPPDATA"); local != "" {
				absCands = append(absCands, filepath.Join(local, "Programs", "orca", "resources", "bin", "orca.exe"))
			}
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				absCands = append(absCands, filepath.Join(home, "AppData", "Local", "Programs", "orca", "resources", "bin", "orca.exe"))
			}
		} else {
			if home, err := os.UserHomeDir(); err == nil && home != "" {
				absCands = append(absCands,
					filepath.Join(home, "Applications", "Orca.app", "Contents", "Resources", "bin", "orca"),
					filepath.Join(home, ".local", "bin", "orca"),
				)
			}
			absCands = append(absCands,
				"/Applications/Orca.app/Contents/Resources/bin/orca",
				"/opt/homebrew/bin/orca",
				"/usr/local/bin/orca",
			)
		}
		for _, c := range absCands {
			if sysutil.IsExecutableFile(c) {
				return resolveOrcaCLIPath(c)
			}
		}
		return ""
	case domain.StationT3Code:
		return resolveT3CLIPath("")
	default:
		return ""
	}
}

func listOrcaTerminalsCached(ctx context.Context, exePath string, maxAge time.Duration) ([]orcaTerminalListEntry, error) {
	callStart := time.Now()
	for {
		orcaTermCacheMu.Lock()
		if maxAge > 0 && orcaTermCacheExe == exePath && !orcaTermCacheAt.IsZero() && time.Since(orcaTermCacheAt) <= maxAge {
			items := orcaTermCacheItems
			orcaTermCacheMu.Unlock()
			return items, nil
		}
		if waitCh := orcaTermCacheFlight; waitCh != nil {
			fStart := orcaTermCacheFlightAt
			orcaTermCacheMu.Unlock()
			select {
			case <-waitCh:
				// Only reuse an in-flight result for BypassCache (maxAge==0) if that flight started at/after our call!
				if maxAge == 0 && !fStart.Before(callStart) {
					maxAge = 500 * time.Millisecond
				}
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		flight := make(chan struct{})
		orcaTermCacheFlight = flight
		orcaTermCacheFlightAt = time.Now()
		orcaTermCacheMu.Unlock()

		cCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
		raw, _, err := runCmdSplitOutput(cCtx, "", "", exePath, "terminal", "list", "--json")
		cancel()

		var parsed []orcaTerminalListEntry
		if err == nil {
			var resp struct {
				Result struct {
					Terminals []orcaTerminalListEntry `json:"terminals"`
				} `json:"result"`
			}
			if uErr := json.Unmarshal(raw, &resp); uErr != nil {
				err = uErr
			} else {
				parsed = resp.Result.Terminals
			}
		}

		orcaTermCacheMu.Lock()
		if err == nil {
			orcaTermCacheExe = exePath
			orcaTermCacheAt = time.Now()
			orcaTermCacheItems = parsed
		}
		orcaTermCacheFlight = nil
		orcaTermCacheFlightAt = time.Time{}
		close(flight)
		orcaTermCacheMu.Unlock()
		return parsed, err
	}
}

var orcaUnixShellWrapRe = regexp.MustCompile(`(?i)^(.+?)\s+-[a-z]*c\s+(.+)$`)

// normalizeOrcaResumeCommand strips Windows `cmd(.exe) /d /s /c "cd /d ""..."" && ..."` or Unix shell `-lc`/`-c` / leading `cd ... &&`
// wrappers returned by `orca search` so the direct CLI resume command works cleanly in PowerShell/cmd/bash/zsh terminals.
func normalizeOrcaResumeCommand(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(raw, "\r", ""), "\n", " "))
	if s == "" {
		return ""
	}
	low := strings.ToLower(s)
	if (strings.HasPrefix(low, "cmd ") || strings.HasPrefix(low, "cmd.exe ")) && strings.Contains(low, " /c ") {
		if idx := strings.Index(low, " /c "); idx >= 0 {
			inner := strings.TrimSpace(s[idx+4:])
			if len(inner) >= 2 && inner[0] == '"' && inner[len(inner)-1] == '"' {
				inner = inner[1 : len(inner)-1]
			}
			// Unescape cmd doubled-quote escaping around arguments while avoiding standalone empty quotes.
			inner = strings.ReplaceAll(inner, `""`, `"`)
			if amp := strings.Index(inner, "&&"); amp >= 0 {
				inner = strings.TrimSpace(inner[amp+2:])
			}
			s = strings.TrimSpace(inner)
			low = strings.ToLower(s)
		}
	} else if m := orcaUnixShellWrapRe.FindStringSubmatch(s); len(m) == 3 {
		fields := strings.Fields(strings.TrimSpace(m[1]))
		if len(fields) >= 1 {
			base := strings.ToLower(filepath.Base(fields[0]))
			if base == "sh" || base == "bash" || base == "zsh" || base == "fish" {
				inner := strings.TrimSpace(m[2])
				if len(inner) >= 2 && ((inner[0] == '\'' && inner[len(inner)-1] == '\'') || (inner[0] == '"' && inner[len(inner)-1] == '"')) {
					inner = inner[1 : len(inner)-1]
				}
				if amp := strings.Index(inner, "&&"); amp >= 0 {
					inner = strings.TrimSpace(inner[amp+2:])
				}
				s = strings.TrimSpace(inner)
				low = strings.ToLower(s)
			}
		}
	}
	if strings.HasPrefix(low, "cd ") {
		if amp := strings.Index(s, "&&"); amp >= 0 {
			s = strings.TrimSpace(s[amp+2:])
		}
	}
	return s
}

func normalizeOrcaTitleKey(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return ""
	}
	return strings.Join(strings.Fields(s), " ")
}

func isStarHelmInternalSearchTitle(title string) bool {
	if title == "" {
		return false
	}
	for _, kw := range []string{
		"钉钉待办智能判定",
		"星舵（StarHelm）的钉钉待办",
		"你是星舵（StarHelm）",
		"钉钉@事件",
		"实时待办记录器",
		"润色回复",
	} {
		if strings.Contains(title, kw) {
			return true
		}
	}
	return false
}

// matchOrcaRecoveredTerminal matches a rotated/rebooted Orca terminal from live terminal & agent lists
// using durable identifiers in priority order: exact Handle -> exact PaneKey -> exact OrcaSessionID -> ConvID -> TaskTitle.
func matchOrcaRecoveredTerminal(req OrcaRecoveryRequest, terms []orcaTerminalListEntry, agents []orcaAgentListEntry) (handle, paneKey, orcaSessID, worktreeID string, found, rebound bool) {
	isExcluded := func(h string) bool {
		return h == "" || (req.ExcludeHandles != nil && req.ExcludeHandles[h])
	}
	byHandle := make(map[string]orcaTerminalListEntry, len(terms))
	byPane := make(map[string]orcaTerminalListEntry, len(terms))
	for _, t := range terms {
		if isExcluded(t.Handle) {
			continue
		}
		byHandle[t.Handle] = t
		if pk := t.paneKey(); pk != "" {
			byPane[pk] = t
		}
	}
	agentByPane := make(map[string]orcaAgentListEntry, len(agents))
	for _, a := range agents {
		if a.PaneKey != "" {
			agentByPane[a.PaneKey] = a
		}
	}

	// Stage 0: exact current handle still alive
	if req.SessionID != "" && !isExcluded(req.SessionID) {
		if t, ok := byHandle[req.SessionID]; ok {
			pk := t.paneKey()
			var osid string
			if a, hasA := agentByPane[pk]; hasA {
				osid = a.OrcaSessionID
			}
			return t.Handle, pk, osid, t.WorktreeID, true, false
		}
	}

	// Stage 1a: durable PaneKey (`tabId:leafId`) — 100% deterministic across reboots
	if req.OrcaPaneKey != "" {
		if t, ok := byPane[req.OrcaPaneKey]; ok && !isExcluded(t.Handle) {
			var osid string
			if a, hasA := agentByPane[req.OrcaPaneKey]; hasA {
				osid = a.OrcaSessionID
			}
			return t.Handle, req.OrcaPaneKey, osid, t.WorktreeID, true, true
		}
	}

	// Stage 1b: durable OrcaSessionID -> PaneKey -> live terminal handle
	if req.OrcaSessionID != "" {
		for _, a := range agents {
			if a.OrcaSessionID == req.OrcaSessionID && a.PaneKey != "" {
				if t, ok := byPane[a.PaneKey]; ok && !isExcluded(t.Handle) {
					return t.Handle, a.PaneKey, a.OrcaSessionID, t.WorktreeID, true, true
				}
			}
		}
	}

	// Stage 1b.5: exact conversation/session UUID match against live Orca terminal titles
	// (Orca's `terminal list` title embeds the resumed CLI command e.g. `cmd.exe - agy ... --conversation "<uuid>"`,
	// so this deterministically rebinds existing tabs even when `orca agent list` returns `orcaSessionId: null`!)
	reqConvID := extractOrcaResumeConversationID(req.OrcaResumeCmd)
	if reqConvID != "" {
		lowConv := strings.ToLower(reqConvID)
		for _, t := range terms {
			if isExcluded(t.Handle) || (req.UsedHandles != nil && req.UsedHandles[t.Handle]) {
				continue
			}
			if strings.Contains(strings.ToLower(t.Title), lowConv) {
				pk := t.paneKey()
				var osid string
				if a, hasA := agentByPane[pk]; hasA {
					osid = a.OrcaSessionID
				}
				return t.Handle, pk, osid, t.WorktreeID, true, true
			}
		}
	}

	// CloseDesktopSession sets ExactOnly=true so fuzzy title matching NEVER kills an unrelated live tab!
	if req.ExactOnly {
		return "", "", "", "", false, false
	}

	// Stage 1c: fallback by Orca tab Title (StarHelm renames every Orca tab to truncateLine(task.Title, 48))
	wantNorm := normalizeOrcaTitleKey(req.TaskTitle)
	wantShort := normalizeOrcaTitleKey(truncateLine(strings.TrimSpace(req.TaskTitle), 48))
	wantRunes := len([]rune(wantNorm))
	if wantNorm != "" {
		bestScore := 0
		var bestUpdated int64
		var bestT orcaTerminalListEntry
		var bestA orcaAgentListEntry
		for _, a := range agents {
			if a.Kind != "" && a.Kind != "terminal" {
				continue
			}
			// Require a real agent session (OrcaSessionID != "" OR explicit agent State != "", since Orca sets orcaSessionId=null for agy!)
			if a.PaneKey == "" || (strings.TrimSpace(a.OrcaSessionID) == "" && strings.TrimSpace(a.State) == "") {
				continue
			}
			// Reject contradicting OrcaSessionID identity!
			if req.OrcaSessionID != "" && a.OrcaSessionID != "" && a.OrcaSessionID != req.OrcaSessionID {
				continue
			}
			t, ok := byPane[a.PaneKey]
			if !ok || isExcluded(t.Handle) {
				continue
			}
			if req.UsedHandles != nil && req.UsedHandles[t.Handle] {
				continue
			}
			// Reject contradicting worktree identity!
			if req.OrcaWorktreeID != "" && t.WorktreeID != "" && t.WorktreeID != req.OrcaWorktreeID {
				continue
			}
			// Reject contradicting conversation UUID embedded in terminal title!
			if reqConvID != "" {
				if tabConv := extractOrcaResumeConversationID(t.Title); tabConv != "" && !strings.EqualFold(tabConv, reqConvID) {
					continue
				}
			}
			at := normalizeOrcaTitleKey(a.Title)
			if at == "" {
				continue
			}
			score := 0
			if at == wantNorm || (wantShort != "" && at == wantShort) {
				score = 100
			} else if wantRunes >= 8 && len([]rune(at)) >= 8 && (strings.HasPrefix(wantNorm, at) || strings.HasPrefix(at, wantNorm)) {
				score = 70
			}
			if score == 0 {
				continue
			}
			if req.OrcaWorktreeID != "" && t.WorktreeID == req.OrcaWorktreeID {
				score += 10
			}
			if score > bestScore || (score == bestScore && a.UpdatedAt > bestUpdated) {
				bestScore = score
				bestUpdated = a.UpdatedAt
				bestT = t
				bestA = a
			}
		}
		if bestScore > 0 {
			return bestT.Handle, bestA.PaneKey, bestA.OrcaSessionID, bestT.WorktreeID, true, true
		}
	}

	return "", "", "", "", false, false
}

func isValidResumeSessionToken(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) < 8 || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		isAlphaNum := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9')
		if !isAlphaNum && ch != '-' && ch != '_' && ch != '.' {
			return false
		}
	}
	return true
}

// extractOrcaResumeConversationID extracts the durable conversation/session identifier from a CLI resume command
// such as `agy --conversation "<uuid>"`, `claude --resume "<uuid>"`, `codex resume "<uuid>"`, or terminal titles embedding them.
func extractOrcaResumeConversationID(rawCmd string) string {
	norm := normalizeOrcaResumeCommand(rawCmd)
	if norm == "" {
		return ""
	}
	tokens := tokenizeCommandFlags(norm)
	for i := 0; i < len(tokens); i++ {
		tok := strings.TrimSpace(tokens[i])
		low := strings.ToLower(tok)
		for _, eqPrefix := range []string{"--conversation=", "--resume=", "-r=", "--session=", "--session-id="} {
			if strings.HasPrefix(low, eqPrefix) {
				val := strings.TrimSpace(tok[len(eqPrefix):])
				if isValidResumeSessionToken(val) {
					return val
				}
			}
		}
		if (low == "--conversation" || low == "--resume" || low == "-r" || low == "--session" || low == "--session-id") && i+1 < len(tokens) {
			val := strings.TrimSpace(tokens[i+1])
			if !strings.HasPrefix(val, "-") && isValidResumeSessionToken(val) {
				return val
			}
		}
		if low == "resume" && i > 0 {
			for j := i + 1; j < len(tokens); j++ {
				cand := strings.TrimSpace(tokens[j])
				if cand == "" {
					continue
				}
				if strings.HasPrefix(cand, "-") {
					lc := strings.ToLower(cand)
					if !strings.Contains(lc, "=") {
						switch lc {
						case "-a", "--ask-for-approval", "-s", "--sandbox", "-m", "--model", "-c", "--config",
							"-C", "--cd", "-p", "--profile", "--add-dir", "--output-schema", "-o", "--output-last-message":
							j++
						}
					}
					continue
				}
				if isValidResumeSessionToken(cand) {
					return cand
				}
			}
		}
	}
	return ""
}

type orcaSearchEvidence struct {
	Snippet string `json:"snippet"`
	Role    string `json:"role"`
}

type orcaSearchHit struct {
	Agent         string             `json:"agent"`
	SessionID     string             `json:"sessionId"`
	Title         string             `json:"title"`
	Cwd           string             `json:"cwd"`
	UpdatedAt     string             `json:"updatedAt"`
	Score         float64            `json:"score"`
	ResumeCommand string             `json:"resumeCommand"`
	Source        struct {
		FilePath string `json:"filePath"`
	} `json:"source"`
	Evidence orcaSearchEvidence `json:"evidence"`
}

func runOrcaSearchHits(ctx context.Context, exePath, query string) []orcaSearchHit {
	q := strings.TrimSpace(query)
	if q == "" {
		return nil
	}
	if runes := []rune(q); len(runes) > 64 {
		q = string(runes[:64])
	}
	cCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	raw, _, err := runCmdSplitOutput(cCtx, "", "", exePath, "search", q, "--limit", "15", "--json")
	if err != nil {
		return nil
	}
	var resp struct {
		Result struct {
			Hits []orcaSearchHit `json:"hits"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return nil
	}
	return resp.Result.Hits
}

func searchOrcaResumeCommand(ctx context.Context, exePath, orcaSessionID, taskID, taskTitle, workspacePath string, usedConvIDs map[string]bool) string {
	// 1. Exact SessionID match first (when CLI sessionId matches)
	if wantSID := strings.TrimSpace(orcaSessionID); wantSID != "" {
		for _, h := range runOrcaSearchHits(ctx, exePath, wantSID) {
			cmd := normalizeOrcaResumeCommand(h.ResumeCommand)
			if cmd == "" {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(h.SessionID), wantSID) {
				return cmd
			}
		}
	}
	// 2. Search by taskTitle and strictly RANK by title / taskID / cwd (NEVER let unrelated snippet mentions hijack!)
	if strings.TrimSpace(taskTitle) == "" {
		return ""
	}
	hits := runOrcaSearchHits(ctx, exePath, taskTitle)
	if wantSID := strings.TrimSpace(orcaSessionID); wantSID != "" {
		for _, h := range hits {
			cmd := normalizeOrcaResumeCommand(h.ResumeCommand)
			if cmd != "" && strings.EqualFold(strings.TrimSpace(h.SessionID), wantSID) {
				return cmd
			}
		}
	}
	return pickBestOrcaSearchResumeCmd(hits, taskID, taskTitle, workspacePath, usedConvIDs)
}

func pickBestOrcaSearchResumeCmd(hits []orcaSearchHit, taskID, taskTitle, workspacePath string, usedConvIDs map[string]bool) string {
	wantNorm := normalizeOrcaTitleKey(taskTitle)
	wantCore := strings.TrimSpace(strings.TrimRight(wantNorm, "。！？.!?…"))
	wantRunes := len([]rune(wantNorm))
	wantCoreRunes := len([]rune(wantCore))
	wantPrefix := wantNorm
	if wantRunes > 12 {
		wantPrefix = string([]rune(wantPrefix)[:12])
	}
	wantCwd := normWinPath(workspacePath)
	taskIDLow := strings.ToLower(strings.TrimSpace(taskID))

	bestScore := 0
	bestCmd := ""
	for _, h := range hits {
		cmd := normalizeOrcaResumeCommand(h.ResumeCommand)
		if cmd == "" || isStarHelmInternalSearchTitle(h.Title) || isStarHelmInternalSearchTitle(h.Evidence.Snippet) {
			continue
		}
		if len(usedConvIDs) > 0 {
			if cid := strings.ToLower(extractOrcaResumeConversationID(cmd)); cid != "" && usedConvIDs[cid] {
				continue
			}
		}
		ht := normalizeOrcaTitleKey(h.Title)
		hs := normalizeOrcaTitleKey(strings.ReplaceAll(strings.ReplaceAll(h.Evidence.Snippet, "[[", ""), "]]", ""))
		lowTitle := strings.ToLower(h.Title)
		lowSnippet := strings.ToLower(h.Evidence.Snippet)
		fp := strings.TrimSpace(h.Source.FilePath)
		if fp != "" {
			fp = upgradeToFullTranscriptPath(fp)
		}
		if taskIDLow != "" && fp != "" && transcriptOwnedByDifferentTask(fp, h.Title, taskID) {
			continue
		}
		ownedByTask := taskIDLow != "" && (strings.Contains(lowTitle, "tasks/"+taskIDLow) ||
			strings.Contains(lowTitle, `tasks\`+taskIDLow) ||
			strings.Contains(lowSnippet, "tasks/"+taskIDLow) ||
			strings.Contains(lowSnippet, `tasks\`+taskIDLow) ||
			(fp != "" && transcriptOwnedByTaskID(fp, h.Title, taskID)))

		score := 0
		if ownedByTask {
			score = 140
		} else if taskIDLow != "" && strings.Contains(lowTitle, taskIDLow) {
			score = 130
		} else if wantNorm != "" && strings.HasPrefix(ht, wantNorm) {
			score = 120
		} else if wantNorm != "" && strings.Contains(ht, wantNorm) {
			score = 100
		} else if wantRunes >= 12 && strings.Contains(ht, wantPrefix) {
			score = 80
		} else if wantRunes >= 10 && strings.Contains(hs, "任务"+wantNorm) {
			score = 70
		} else if (wantRunes >= 6 && strings.HasPrefix(hs, wantNorm)) || (wantCoreRunes >= 6 && strings.HasPrefix(hs, wantCore)) {
			// Direct StarHelm user prompts (e.g. local tasks) start immediately with the task title,
			// while CLIs like Antigravity auto-summarize `h.Title` into a shorter phrase.
			if strings.EqualFold(strings.TrimSpace(h.Evidence.Role), "user") ||
				strings.Contains(hs, "本任务由星舵") ||
				strings.Contains(hs, "任务回写约束") {
				score = 85
			}
		}
		if score == 0 && fp != "" && (wantRunes >= 6 || wantCoreRunes >= 6) && transcriptFirstPromptMatchesTitle(fp, wantNorm, wantCore) {
			score = 95
		}
		if score == 0 {
			continue
		}
		if wantCwd != "" && h.Cwd != "" {
			hc := normWinPath(h.Cwd)
			if hc == wantCwd {
				score += 25
			} else if !strings.HasPrefix(hc, wantCwd) && !strings.HasPrefix(wantCwd, hc) {
				// Never let a conversation from an unrelated workspace hijack resumeCmd via casual snippet/title overlap
				// unless its transcript is positively verified as owned by this taskID!
				if !ownedByTask {
					continue
				}
				score -= 20
			}
		}
		if score > bestScore {
			bestScore = score
			bestCmd = cmd
		}
	}
	if bestScore >= 60 {
		return bestCmd
	}
	return ""
}

func invalidateOrcaListCaches() {
	orcaTermCacheMu.Lock()
	orcaTermCacheAt = time.Time{}
	orcaTermCacheMu.Unlock()
	orcaAgentCacheMu.Lock()
	orcaAgentCacheAt = time.Time{}
	orcaAgentCacheMu.Unlock()
}

func reopenOrcaTerminalSession(ctx context.Context, exePath string, req OrcaRecoveryRequest, resumeCmd string) (handle, paneKey, worktreeID string, err error) {
	resumeCmd = EnrichOrcaResumeCommandWithSandbox(resumeCmd, req.PermissionMode, req.Sandbox)
	if resumeCmd == "" {
		return "", "", "", errors.New("未找到可恢复的历史会话命令")
	}
	ensureOrcaRunning(ctx, exePath)
	sel := ""
	if wt := strings.TrimSpace(req.OrcaWorktreeID); wt != "" {
		if strings.HasPrefix(wt, "folder:") || strings.HasPrefix(wt, "id:") || strings.HasPrefix(wt, "path:") {
			sel = wt
		} else {
			sel = "id:" + wt
		}
	} else {
		target := resolveOrcaDesktopTarget(ctx, exePath, RunSpec{
			RepoPath: req.RepoPath,
			WorkDir:  req.WorkspacePath,
		})
		sel = target.WorktreeSelector
	}
	if sel == "" {
		if wp := strings.TrimSpace(req.WorkspacePath); wp != "" {
			sel = "path:" + wp
		} else if rp := strings.TrimSpace(req.RepoPath); rp != "" {
			sel = "path:" + rp
		}
	}
	args := []string{"terminal", "create"}
	if sel != "" {
		args = append(args, "--worktree", sel)
	}
	// On Windows, explicitly use cmd.exe instead of user's interactive pwsh.exe (which loads Oh-My-Posh + PSReadLine
	// InlineView predictions that collide with Orca's PTY --command typing and mangle the resume command!).
	if runtime.GOOS == "windows" {
		args = append(args, "--shell", "cmd.exe")
	}
	shortTitle := truncateLine(strings.TrimSpace(req.TaskTitle), 48)
	if shortTitle != "" {
		args = append(args, "--title", shortTitle)
	}
	args = append(args, "--command", resumeCmd, "--keep-open", "--json")
	cCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	raw, errOut, runErr := runCmdSplitOutput(cCtx, "", "", exePath, args...)
	cancel()
	// Always invalidate caches once `terminal create` was attempted (even on timeout, Orca may have spawned the tab!).
	invalidateOrcaListCaches()
	if runErr != nil {
		return "", "", "", fmt.Errorf("重建 Orca 会话终端失败：%s", truncateLine(formatCmdErrDetail(raw, errOut), 180))
	}
	handle = extractOrcaTerminalHandle(raw)
	if handle == "" {
		return "", "", "", errors.New("Orca 创建恢复终端未返回句柄")
	}
	// Use fresh bounded context so an expiring caller deadline never drops the new tab's PaneKey!
	metaCtx, metaCancel := context.WithTimeout(context.Background(), 5*time.Second)
	pk, wtID := resolveOrcaTerminalMeta(metaCtx, exePath, handle)
	if pk == "" {
		time.Sleep(300 * time.Millisecond)
		pk, wtID = resolveOrcaTerminalMeta(metaCtx, exePath, handle)
	}
	metaCancel()
	if shortTitle != "" {
		go func(exe, tid, title string) {
			rCtx, rCancel := context.WithTimeout(context.Background(), 4*time.Second)
			_, _, _ = runCmdSplitOutput(rCtx, "", "", exe, "terminal", "rename", "--terminal", tid, "--title", title)
			rCancel()
			pCtx, pCancel := context.WithTimeout(context.Background(), 4*time.Second)
			_, _, _ = runCmdSplitOutput(pCtx, "", "", exe, "terminal", "set-pane-title", "--terminal", tid, "--title", title)
			pCancel()
		}(exePath, handle, shortTitle)
	}
	// Give the resumed CLI TUI up to 6s to render the restored conversation before reading its screen,
	// then confirm the CLI prompt is actually drawn (guards cmd.exe premature tui-idle on Windows).
	wCtx, wCancel := context.WithTimeout(ctx, 7*time.Second)
	_, _, _ = runCmdSplitOutput(wCtx, "", "", exePath, "terminal", "wait", "--terminal", handle, "--for", "tui-idle", "--timeout-ms", "6000", "--json")
	wCancel()
	waitOrcaFallbackTUIReady(ctx, exePath, handle)
	return handle, pk, wtID, nil
}

// CloseDesktopSession terminates and closes the Orca desktop terminal tab (and its agent process)
// opened for a task once the task is accepted/completed in StarHelm. Never reopens closed tabs or fuzzy-matches unrelated tabs.
func CloseDesktopSession(ctx context.Context, stationID domain.StationID, exePath string, req OrcaRecoveryRequest) error {
	switch stationID {
	case domain.StationOrca:
		exePath = resolveOrcaCLIPath(exePath)
		sid := strings.TrimSpace(req.SessionID)
		if strings.HasPrefix(sid, "orca_session_id:") {
			return nil
		}
		if tid := strings.TrimSpace(req.TaskID); tid != "" {
			unlock := lockOrcaTaskRecovery(tid)
			defer unlock()
			orcaRecentReopens.Delete(tid)
		}
		req.AllowReopen = false
		req.ExactOnly = true
		req.BypassCache = true
		rec := ResolveOrRecoverOrcaSession(ctx, exePath, req)
		handle := strings.TrimSpace(rec.SessionID)
		if !rec.Found || handle == "" {
			return nil
		}
		cCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
		defer cancel()
		_, _, err := runCmdSplitOutput(cCtx, "", "", exePath, "terminal", "close", "--terminal", handle, "--tab", "--json")
		invalidateOrcaListCaches()
		return err
	case domain.StationT3Code:
		// T3 Code CLI (`t3 thread`) does not expose a remote `close` subcommand; active StarHelm runner
		// processes are stopped via Abort() by the scheduler.
		return nil
	default:
		return nil
	}
}

// orcaTaskRecoverMu serializes Stage-2 Orca reopen & CloseDesktopSession per taskID across syncDesktopSessionInternal,
// orcaSession.run, watchTerminal, SendTerminalInput, and OpenInDesktopApp so concurrent callers never spawn duplicate tabs.
var (
	orcaTaskRecoverMu sync.Map // taskID -> *sync.Mutex
	orcaRecentReopens sync.Map // taskID -> orcaRecentReopenEntry
)

type orcaRecentReopenEntry struct {
	handle     string
	paneKey    string
	worktreeID string
	resumeCmd  string
	at         time.Time
}

// EvictOrcaRecentReopen removes any cached Stage-2 reopen handle for taskID (e.g. on close, archive, or fresh launch).
func EvictOrcaRecentReopen(taskID string) {
	if id := strings.TrimSpace(taskID); id != "" {
		orcaRecentReopens.Delete(id)
	}
}

func lockOrcaTaskRecovery(taskID string) func() {
	id := strings.TrimSpace(taskID)
	if id == "" {
		return func() {}
	}
	v, _ := orcaTaskRecoverMu.LoadOrStore(id, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// ResolveOrRecoverOrcaSession resolves an Orca session across Orca restarts / PC reboots:
// Stage 0: current handle still alive;
// Stage 0.5: recent Stage-2 reopen handle for this taskID still alive;
// Stage 1: rebind to surviving tab via PaneKey / OrcaSessionID / ConvID / TaskTitle;
// Stage 2: find original CLI resumeCommand via `orca search` and (when AllowReopen is true) reopen it in Orca.
func ResolveOrRecoverOrcaSession(ctx context.Context, exePath string, req OrcaRecoveryRequest) DesktopSessionInfo {
	exePath = resolveOrcaCLIPath(exePath)
	sid := strings.TrimSpace(req.SessionID)
	if strings.HasPrefix(sid, "orca_session_id:") {
		return DesktopSessionInfo{Found: true, SessionID: sid, OrcaSessionID: strings.TrimPrefix(sid, "orca_session_id:")}
	}
	if req.AllowReopen && strings.TrimSpace(req.TaskID) != "" {
		unlock := lockOrcaTaskRecovery(req.TaskID)
		defer unlock()
	}
	var (
		terms    []orcaTerminalListEntry
		termErr  error
		agents   []orcaAgentListEntry
		agentErr error
		wg       sync.WaitGroup
	)
	cacheAge := 2 * time.Second
	if req.BypassCache {
		cacheAge = 0
	}
	wg.Add(2)
	go func() {
		defer wg.Done()
		terms, termErr = listOrcaTerminalsCached(ctx, exePath, cacheAge)
	}()
	go func() {
		defer wg.Done()
		agents, agentErr = fetchOrcaAgentListCached(ctx, exePath, cacheAge)
	}()
	wg.Wait()

	// If Orca CLI itself failed/timed out (e.g. Orca Desktop not booted yet), NEVER fall through to Stage 2 reopen!
	if termErr != nil {
		return DesktopSessionInfo{
			Found:         false,
			OrcaResumeCmd: normalizeOrcaResumeCommand(req.OrcaResumeCmd),
		}
	}

	// Guard against Orca mid-restart / mid-update transient empty terminal list (`ok: true, terminals: []`):
	// before assuming every terminal was closed and triggering Stage-2 reopen, re-check once after a brief settle
	// and verify Orca runtime is actually ready/reachable.
	if req.AllowReopen && len(terms) == 0 && (sid != "" || strings.TrimSpace(req.OrcaPaneKey) != "" || strings.TrimSpace(req.OrcaSessionID) != "" || strings.TrimSpace(req.OrcaResumeCmd) != "") {
		select {
		case <-time.After(1500 * time.Millisecond):
		case <-ctx.Done():
			return DesktopSessionInfo{
				Found:         false,
				OrcaResumeCmd: normalizeOrcaResumeCommand(req.OrcaResumeCmd),
			}
		}
		retryTerms, retryErr := listOrcaTerminalsCached(ctx, exePath, 0)
		if retryErr != nil {
			return DesktopSessionInfo{
				Found:         false,
				OrcaResumeCmd: normalizeOrcaResumeCommand(req.OrcaResumeCmd),
			}
		}
		if len(retryTerms) > 0 {
			terms = retryTerms
			agents, agentErr = fetchOrcaAgentListCached(ctx, exePath, 0)
		} else {
			stCtx, stCancel := context.WithTimeout(ctx, 4*time.Second)
			stRaw, _, stErr := runCmdSplitOutput(stCtx, "", "", exePath, "status", "--json")
			stCancel()
			var stResp struct {
				OK     bool `json:"ok"`
				Result struct {
					App struct {
						Running bool `json:"running"`
					} `json:"app"`
					Runtime struct {
						State     string `json:"state"`
						Reachable bool   `json:"reachable"`
					} `json:"runtime"`
				} `json:"result"`
			}
			if stErr != nil || json.Unmarshal(stRaw, &stResp) != nil || !stResp.Result.App.Running || !stResp.Result.Runtime.Reachable {
				return DesktopSessionInfo{
					Found:         false,
					OrcaResumeCmd: normalizeOrcaResumeCommand(req.OrcaResumeCmd),
				}
			}
		}
	}

	// Stage 0 FIRST: if the exact stored handle is still alive (and not excluded), return it immediately without consulting stale caches!
	if sid != "" && (req.ExcludeHandles == nil || !req.ExcludeHandles[sid]) {
		for _, tm := range terms {
			if tm.Handle == sid {
				pk := tm.paneKey()
				var osid string
				for _, a := range agents {
					if a.PaneKey != "" && a.PaneKey == pk {
						osid = a.OrcaSessionID
						break
					}
				}
				return DesktopSessionInfo{
					Found:          true,
					SessionID:      tm.Handle,
					OrcaPaneKey:    pk,
					OrcaSessionID:  osid,
					OrcaWorktreeID: tm.WorktreeID,
					OrcaResumeCmd:  normalizeOrcaResumeCommand(req.OrcaResumeCmd),
					Rebound:        false,
				}
			}
		}
	}

	// Stage 0.5: Deduplicate reopen callers — if a tab was recently reopened for this taskID and that exact handle
	// is still alive in `terms` (and not excluded/owned by another task), rebind to it immediately!
	if tid := strings.TrimSpace(req.TaskID); tid != "" {
		if rawEntry, ok := orcaRecentReopens.Load(tid); ok {
			ent := rawEntry.(orcaRecentReopenEntry)
			if time.Since(ent.at) <= 10*time.Minute && ent.handle != "" &&
				(req.ExcludeHandles == nil || !req.ExcludeHandles[ent.handle]) &&
				(req.UsedHandles == nil || !req.UsedHandles[ent.handle]) {
				for _, tm := range terms {
					if tm.Handle == ent.handle {
						pk := tm.paneKey()
						if pk == "" {
							pk = ent.paneKey
						}
						wt := tm.WorktreeID
						if wt == "" {
							wt = ent.worktreeID
						}
						var osid string
						if pk != "" {
							for _, a := range agents {
								if a.PaneKey == pk {
									osid = a.OrcaSessionID
									break
								}
							}
						}
						rc := normalizeOrcaResumeCommand(req.OrcaResumeCmd)
						if rc == "" {
							rc = ent.resumeCmd
						}
						return DesktopSessionInfo{
							Found:          true,
							SessionID:      ent.handle,
							OrcaPaneKey:    pk,
							OrcaSessionID:  osid,
							OrcaWorktreeID: wt,
							OrcaResumeCmd:  rc,
							Rebound:        ent.handle != sid,
						}
					}
				}
			}
		}
	}

	if handle, pk, osid, wtID, found, rebound := matchOrcaRecoveredTerminal(req, terms, agents); found {
		return DesktopSessionInfo{
			Found:          true,
			SessionID:      handle,
			OrcaPaneKey:    pk,
			OrcaSessionID:  osid,
			OrcaWorktreeID: wtID,
			OrcaResumeCmd:  normalizeOrcaResumeCommand(req.OrcaResumeCmd),
			Rebound:        rebound,
		}
	}

	// If `orca agent list` failed/timed out while live tabs exist, DO NOT fall through to Stage 2 reopen (Stages 1b/1c could not see live tabs)!
	if agentErr != nil && len(terms) > 0 {
		return DesktopSessionInfo{
			Found:         false,
			OrcaResumeCmd: normalizeOrcaResumeCommand(req.OrcaResumeCmd),
		}
	}

	// Collect conversation IDs already open in other tasks' tabs so searchOrcaResumeCommand never hijacks another task's conversation.
	usedConvIDs := map[string]bool{}
	for _, tm := range terms {
		if req.UsedHandles != nil && req.UsedHandles[tm.Handle] {
			if cid := strings.ToLower(extractOrcaResumeConversationID(tm.Title)); cid != "" {
				usedConvIDs[cid] = true
			}
		}
	}

	// Keep persisted OrcaResumeCmd normalized-raw (without baking PermissionMode flags into SQLite),
	// and apply EnrichOrcaResumeCommandWithSandbox at reopen time so mode downgrades stay respected.
	resumeCmd := normalizeOrcaResumeCommand(req.OrcaResumeCmd)
	if resumeCmd == "" && (strings.TrimSpace(req.OrcaSessionID) != "" || strings.TrimSpace(req.TaskTitle) != "") {
		wp := strings.TrimSpace(req.WorkspacePath)
		if wp == "" {
			wp = strings.TrimSpace(req.RepoPath)
		}
		resumeCmd = normalizeOrcaResumeCommand(searchOrcaResumeCommand(ctx, exePath, req.OrcaSessionID, req.TaskID, req.TaskTitle, wp, usedConvIDs))
	}
	if resumeCmd != "" && req.AllowReopen {
		if req.TryAcquireReopen == nil || req.TryAcquireReopen() {
			if handle, pk, wtID, err := reopenOrcaTerminalSession(ctx, exePath, req, resumeCmd); err == nil && handle != "" {
				if tid := strings.TrimSpace(req.TaskID); tid != "" {
					orcaRecentReopens.Store(tid, orcaRecentReopenEntry{
						handle:     handle,
						paneKey:    pk,
						worktreeID: wtID,
						resumeCmd:  resumeCmd,
						at:         time.Now(),
					})
				}
				return DesktopSessionInfo{
					Found:          true,
					SessionID:      handle,
					OrcaPaneKey:    pk,
					OrcaWorktreeID: wtID,
					OrcaResumeCmd:  resumeCmd,
					Rebound:        true,
					Reopened:       true,
				}
			}
		}
	}

	return DesktopSessionInfo{
		Found:         false,
		OrcaResumeCmd: resumeCmd,
	}
}

var (
	orcaAgentCacheMu       sync.Mutex
	orcaAgentCacheAt       time.Time
	orcaAgentCacheExe      string
	orcaAgentCacheItems    []orcaAgentListEntry
	orcaAgentCacheFlight   chan struct{}
	orcaAgentCacheFlightAt time.Time
)

func fetchOrcaAgentListCached(ctx context.Context, exePath string, maxAge time.Duration) ([]orcaAgentListEntry, error) {
	callStart := time.Now()
	for {
		orcaAgentCacheMu.Lock()
		if maxAge > 0 && orcaAgentCacheExe == exePath && !orcaAgentCacheAt.IsZero() && time.Since(orcaAgentCacheAt) <= maxAge {
			items := orcaAgentCacheItems
			orcaAgentCacheMu.Unlock()
			return items, nil
		}
		if waitCh := orcaAgentCacheFlight; waitCh != nil {
			fStart := orcaAgentCacheFlightAt
			orcaAgentCacheMu.Unlock()
			select {
			case <-waitCh:
				if maxAge == 0 && !fStart.Before(callStart) {
					maxAge = 500 * time.Millisecond
				}
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		flight := make(chan struct{})
		orcaAgentCacheFlight = flight
		orcaAgentCacheFlightAt = time.Now()
		orcaAgentCacheMu.Unlock()

		cCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		raw, _, err := runCmdSplitOutput(cCtx, "", "", exePath, "agent", "list", "--json")
		cancel()

		var parsed []orcaAgentListEntry
		if err == nil {
			var resp struct {
				Result struct {
					Agents []orcaAgentListEntry `json:"agents"`
				} `json:"result"`
			}
			if uErr := json.Unmarshal(raw, &resp); uErr != nil {
				err = uErr
			} else {
				parsed = resp.Result.Agents
			}
		}

		orcaAgentCacheMu.Lock()
		if err == nil {
			orcaAgentCacheExe = exePath
			orcaAgentCacheAt = time.Now()
			orcaAgentCacheItems = parsed
		}
		orcaAgentCacheFlight = nil
		orcaAgentCacheFlightAt = time.Time{}
		close(flight)
		orcaAgentCacheMu.Unlock()
		return parsed, err
	}
}

func matchOrcaAgentStatus(agents []orcaAgentListEntry, info orcaLaunchInfo) orcaAgentStatus {
	for _, a := range agents {
		if (info.OrcaSessionID != "" && a.OrcaSessionID == info.OrcaSessionID) ||
			(info.PaneKey != "" && a.PaneKey == info.PaneKey) {
			return orcaAgentStatus{Found: true, ExactMatch: true, State: strings.ToLower(a.State), LastAssistantMessage: strings.TrimSpace(a.LastAssistantMessage), OrcaSessionID: a.OrcaSessionID, UpdatedAt: a.UpdatedAt}
		}
	}
	// Only allow WorktreeID-only fallback when there is NO terminal handle (pure worktree chat);
	// for managed terminal sessions, cross-matching another tab in the same folder poisons OrcaSessionID/State!
	if info.TerminalHandle == "" && info.WorktreeID != "" && info.PaneKey == "" && info.OrcaSessionID == "" {
		matchIdx := -1
		matchCnt := 0
		for i, a := range agents {
			if a.WorktreeID == info.WorktreeID {
				matchIdx = i
				matchCnt++
			}
		}
		if matchCnt == 1 && matchIdx >= 0 {
			a := agents[matchIdx]
			return orcaAgentStatus{Found: true, ExactMatch: false, State: strings.ToLower(a.State), LastAssistantMessage: strings.TrimSpace(a.LastAssistantMessage), OrcaSessionID: a.OrcaSessionID, UpdatedAt: a.UpdatedAt}
		}
	}
	return orcaAgentStatus{}
}

func queryOrcaAgentStateCached(ctx context.Context, exePath string, info orcaLaunchInfo, maxAge time.Duration) orcaAgentStatus {
	items, err := fetchOrcaAgentListCached(ctx, exePath, maxAge)
	if err != nil || len(items) == 0 {
		return orcaAgentStatus{}
	}
	return matchOrcaAgentStatus(items, info)
}

func queryOrcaAgentStateOnce(ctx context.Context, exePath string, info orcaLaunchInfo) orcaAgentStatus {
	return queryOrcaAgentStateCached(ctx, exePath, info, 0)
}

func (o *orcaSession) queryOrcaAgentState(info orcaLaunchInfo) orcaAgentStatus {
	return queryOrcaAgentStateOnce(o.ctx, o.spec.ExecutablePath, info)
}

func (o *orcaSession) isSendInFlight() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.sendInFlight > 0
}

func (o *orcaSession) inSteerGrace() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.sendInFlight > 0 || (!o.steerGraceUntil.IsZero() && time.Now().Before(o.steerGraceUntil))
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

func (o *orcaSession) steerGuardSnapshot() (int64, string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.steerSentAtMs, o.steerSentText
}

func (o *orcaSession) extendSteerGrace(d time.Duration) {
	o.mu.Lock()
	o.steerGraceUntil = time.Now().Add(d)
	o.mu.Unlock()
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
					o.emit(AgentEvent{Kind: EventFailed, Error: "Orca 桌面端对话会话暂时无法读取或已关闭，后台将继续尝试恢复连接。"})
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
			emitStep("OUT", truncateMarkdown(lastMsg, 16000))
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
				promptTxt := strings.TrimSpace(lastMsg)
				if promptTxt == "" {
					promptTxt = "Orca 桌面端对话正在等待你的确认，请在 Orca 中直接回复，回复后星舵会自动同步。"
				} else {
					promptTxt = truncateMarkdown(promptTxt, 1200)
				}
				o.emit(AgentEvent{
					Kind: EventCheckpoint,
					Checkpoint: &domain.Checkpoint{
						ID:        "cp_" + uuid.NewString()[:8],
						TaskID:    o.spec.TaskID,
						RunID:     o.spec.RunID,
						Kind:      "question",
						Title:     "Orca 对话等待你回复或确认",
						Prompt:    promptTxt,
						CreatedAt: time.Now().UTC(),
					},
				})
			}
		case "failed", "error":
			if !o.isStopped() {
				if waitingNotified {
					waitingNotified = false
					o.emit(AgentEvent{Kind: EventCheckpointCleared})
				}
				errSummary := truncateLine(lastMsg, 220)
				if errSummary == "" {
					errSummary = "Orca 桌面端对话执行异常"
				}
				o.emit(AgentEvent{Kind: EventFailed, Error: errSummary})
			}
			return
		case "done", "idle", "completed":
			fastAdvanced := (st.ExactMatch && st.UpdatedAt > baseUpdatedAt) || (lastMsg != "" && lastMsg != baseLastMsg)
			if o.isSendInFlight() || (o.inSteerGrace() && !sawWorking && !fastAdvanced) {
				doneTicks = 0
				continue
			}
			doneTicks++
			if waitingNotified && doneTicks >= 2 {
				waitingNotified = false
				o.emit(AgentEvent{Kind: EventCheckpointCleared})
			}
			if (sawWorking && doneTicks >= 2) || (reattachNoPrompt && doneTicks >= 2) || (fastAdvanced && doneTicks >= 2) {
				sum := truncateMarkdown(lastMsg, 16000)
				if sum == "" {
					sum = "Orca 桌面端本轮对话已完成，你可以直接在 Orca 桌面端继续追问或在星舵验收。"
				}
				o.emit(AgentEvent{Kind: EventCompleted, Summary: sum})
				return
			}
		}
	}
}

// orcaCursor safely unmarshals Orca cursor fields whether emitted as JSON strings ("279392"),
// JSON integers (279392), or null — never failing response parsing on type mismatch.
type orcaCursor struct {
	Valid bool
	Value int64
}

func (c *orcaCursor) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	if s == "" || s == "null" {
		c.Valid = false
		c.Value = 0
		return nil
	}
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if s == "" {
		c.Valid = false
		return nil
	}
	var v int64
	if _, err := fmt.Sscanf(s, "%d", &v); err != nil {
		c.Valid = false
		return nil
	}
	c.Valid = true
	c.Value = v
	return nil
}

type orcaTerminalReadResp struct {
	OK     bool `json:"ok"`
	Result struct {
		Terminal struct {
			Handle       string     `json:"handle"`
			Status       string     `json:"status"`
			Source       string     `json:"source"`
			Tail         []string   `json:"tail"`
			Truncated    bool       `json:"truncated"`
			Limited      bool       `json:"limited"`
			OldestCursor orcaCursor `json:"oldestCursor"`
			NextCursor   orcaCursor `json:"nextCursor"`
			LatestCursor orcaCursor `json:"latestCursor"`
		} `json:"terminal"`
	} `json:"result"`
}

func parseOrcaTerminalReadResp(raw []byte) (orcaTerminalReadResp, bool) {
	var resp orcaTerminalReadResp
	if len(bytes.TrimSpace(raw)) == 0 {
		return resp, false
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return resp, false
	}
	if resp.Result.Terminal.Status == "" && resp.Result.Terminal.Handle == "" && len(resp.Result.Terminal.Tail) == 0 {
		return resp, false
	}
	return resp, true
}

// IsOrcaTerminalGoneErr reports whether an Orca CLI error indicates the terminal tab/handle was closed or expired.
func IsOrcaTerminalGoneErr(detail string, err error) bool {
	return isOrcaTerminalGoneErr(detail, err)
}

func isOrcaTerminalGoneErr(detail string, err error) bool {
	low := strings.ToLower(detail)
	if err != nil {
		low += " " + strings.ToLower(err.Error())
	}
	for _, kw := range []string{
		"terminal not found",
		"terminal exited",
		"terminal closed",
		"stale terminal",
		"terminal_handle_stale",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func (o *orcaSession) watchTerminal(termID string, info orcaLaunchInfo, baseUpdatedAt int64, baseLastMsg string, reattachNoPrompt, skipFullBackfill bool, emitStep func(string, string)) {
	watchCtx, watchCancel := context.WithCancel(o.ctx)
	defer watchCancel()

	// Decouple agent-state & terminal-meta CLI queries onto an async goroutine so `orca agent list`
	// (0.5s–4s) NEVER blocks live terminal screen rendering!
	var metaMu sync.Mutex
	sharedPaneKey := info.PaneKey
	sharedWorktreeID := info.WorktreeID
	sharedOrcaSessID := info.OrcaSessionID
	stateCh := make(chan orcaAgentStatus, 1)
	go func() {
		localInfo := info
		metaRetries := 0
		forceFresh := false
		for {
			if watchCtx.Err() != nil || o.isStopped() {
				return
			}
			curTID := o.SessionID()
			if curTID != "" && curTID != localInfo.TerminalHandle && !strings.HasPrefix(curTID, "orca_session_id:") {
				localInfo.TerminalHandle = curTID
				metaMu.Lock()
				localInfo.PaneKey = sharedPaneKey
				localInfo.WorktreeID = sharedWorktreeID
				localInfo.OrcaSessionID = sharedOrcaSessID
				metaMu.Unlock()
				metaRetries = 0
			}
			if localInfo.PaneKey == "" && metaRetries < 3 {
				metaRetries++
				pk, wtID := resolveOrcaTerminalMeta(watchCtx, o.spec.ExecutablePath, localInfo.TerminalHandle)
				if pk != "" || (wtID != "" && localInfo.WorktreeID == "") {
					metaMu.Lock()
					if pk != "" {
						localInfo.PaneKey = pk
						sharedPaneKey = pk
					}
					if wtID != "" && localInfo.WorktreeID == "" {
						localInfo.WorktreeID = wtID
						sharedWorktreeID = wtID
					}
					metaMu.Unlock()
					if !o.isStopped() {
						o.emit(AgentEvent{
							Kind:           EventSessionID,
							OrcaPaneKey:    localInfo.PaneKey,
							OrcaWorktreeID: localInfo.WorktreeID,
						})
					}
				}
			}
			_, fastActive := o.fastPollWait()
			maxAge := 1400 * time.Millisecond
			if forceFresh {
				maxAge = 0
				forceFresh = false
			} else if fastActive {
				maxAge = 500 * time.Millisecond
			}
			st := queryOrcaAgentStateCached(watchCtx, o.spec.ExecutablePath, localInfo, maxAge)
			if st.Found {
				if st.ExactMatch && st.OrcaSessionID != "" && localInfo.OrcaSessionID == "" {
					localInfo.OrcaSessionID = st.OrcaSessionID
					metaMu.Lock()
					sharedOrcaSessID = st.OrcaSessionID
					metaMu.Unlock()
				}
				select {
				case stateCh <- st:
				default:
					select {
					case <-stateCh:
					default:
					}
					select {
					case stateCh <- st:
					default:
					}
				}
			}
			interval := 1600 * time.Millisecond
			if _, fast := o.fastPollWait(); fast {
				interval = 750 * time.Millisecond
			}
			t := time.NewTimer(interval)
			select {
			case <-watchCtx.Done():
				t.Stop()
				return
			case <-o.stateWake:
				t.Stop()
				forceFresh = true
			case <-t.C:
			}
		}
	}()

	var lastScreen string
	var accScreen string
	var lastTail []string
	var lastAgentMsg = baseLastMsg
	var lastAgentState string
	seenMilestones := map[string]bool{}
	sawWorking := false
	observedTailChange := false
	doneTicks := 0
	nonWaitingTicks := 0
	waitingNotified := false
	waitingStateKind := ""
	activeCPID := ""
	lastWaitingSig := ""
	consecErrs := 0
	exitedTicks := 0
	reopenAttempts := 0
	curResumeCmd := strings.TrimSpace(o.spec.OrcaResumeCmd)
	var lastResumeLookupAt time.Time
	resumeLookupAttempts := 0
	var resumeLookupInFlight atomic.Bool
	transientWarned := false
	didInitialBackfill := false
	everUsedSSOT := false
	var lastLatestCursor int64
	inPicker := false
	lastScreenChangeAt := time.Now()
	var lastPollStart time.Time

	maybeDiscoverResumeCmd := func(force bool) {
		metaMu.Lock()
		hasCmd := curResumeCmd != ""
		osidSnap := info.OrcaSessionID
		if osidSnap == "" {
			osidSnap = sharedOrcaSessID
		}
		metaMu.Unlock()
		if hasCmd || o.isStopped() || !resumeLookupInFlight.CompareAndSwap(false, true) {
			return
		}
		if !force && (resumeLookupAttempts >= 3 || (!lastResumeLookupAt.IsZero() && time.Since(lastResumeLookupAt) < 20*time.Second)) {
			resumeLookupInFlight.Store(false)
			return
		}
		resumeLookupAttempts++
		lastResumeLookupAt = time.Now()
		go func(exe, osid, taskID, title, workDir string) {
			defer resumeLookupInFlight.Store(false)
			cmd := normalizeOrcaResumeCommand(searchOrcaResumeCommand(watchCtx, exe, osid, taskID, title, workDir, nil))
			if cmd != "" && !o.isStopped() {
				metaMu.Lock()
				if curResumeCmd == "" {
					curResumeCmd = cmd
				}
				metaMu.Unlock()
				// Emit ONLY OrcaResumeCmd so an in-flight lookup can never clobber a newer reopened SessionID/PaneKey!
				o.emit(AgentEvent{
					Kind:          EventSessionID,
					OrcaResumeCmd: cmd,
				})
			}
		}(o.spec.ExecutablePath, osidSnap, o.spec.TaskID, o.spec.TaskTitle, o.spec.WorkDir)
	}

	tryRecoverClosedTerminal := func(exited bool) (recovered bool, shouldReturn bool) {
		invalidateOrcaListCaches()

		metaMu.Lock()
		if info.PaneKey == "" && sharedPaneKey != "" {
			info.PaneKey = sharedPaneKey
		}
		if info.WorktreeID == "" && sharedWorktreeID != "" {
			info.WorktreeID = sharedWorktreeID
		}
		if info.OrcaSessionID == "" && sharedOrcaSessID != "" {
			info.OrcaSessionID = sharedOrcaSessID
		}
		resumeCmdSnap := curResumeCmd
		metaMu.Unlock()

		o.mu.Lock()
		permModeSnap := o.spec.PermissionMode
		sandboxSnap := o.spec.Sandbox
		o.mu.Unlock()

		var exclude map[string]bool
		if exited && termID != "" {
			exclude = map[string]bool{termID: true}
			// Close the dead `--keep-open` exited tab first so Orca doesn't accumulate zombie exited tabs!
			cCtx, cCancel := context.WithTimeout(context.Background(), 4*time.Second)
			_, _, _ = runCmdSplitOutput(cCtx, "", "", o.spec.ExecutablePath, "terminal", "close", "--terminal", termID, "--tab", "--json")
			cCancel()
			invalidateOrcaListCaches()
		}

		allowReopen := reopenAttempts < 2 && !o.isStopped()
		rec := ResolveOrRecoverOrcaSession(o.ctx, o.spec.ExecutablePath, OrcaRecoveryRequest{
			TaskID:         o.spec.TaskID,
			SessionID:      "", // dead/exited handle already gone; force Stage-1 match or Stage-2 reopen
			TaskTitle:      o.spec.TaskTitle,
			RepoPath:       o.spec.RepoPath,
			WorkspacePath:  o.spec.WorkDir,
			OrcaPaneKey:    info.PaneKey,
			OrcaSessionID:  info.OrcaSessionID,
			OrcaWorktreeID: info.WorktreeID,
			OrcaResumeCmd:  resumeCmdSnap,
			PermissionMode: permModeSnap,
			Sandbox:        sandboxSnap,
			AllowReopen:    allowReopen,
			BypassCache:    true,
			UsedHandles:    o.spec.UsedHandles,
			ExcludeHandles: exclude,
		})
		if rec.OrcaResumeCmd != "" {
			metaMu.Lock()
			if curResumeCmd == "" {
				curResumeCmd = rec.OrcaResumeCmd
			}
			resumeCmdSnap = curResumeCmd
			metaMu.Unlock()
		}
		if o.isStopped() {
			if o.isAborted() && rec.Reopened && strings.TrimSpace(rec.SessionID) != "" {
				EvictOrcaRecentReopen(o.spec.TaskID)
				cCtx, cCancel := context.WithTimeout(context.Background(), 4*time.Second)
				CloseDesktopSession(cCtx, domain.StationOrca, o.spec.ExecutablePath, OrcaRecoveryRequest{
					TaskID:      o.spec.TaskID,
					SessionID:   rec.SessionID,
					OrcaPaneKey: rec.OrcaPaneKey,
					ExactOnly:   true,
					BypassCache: true,
				})
				cCancel()
			}
			return false, false
		}
		if !rec.Found || rec.SessionID == "" || rec.SessionID == termID {
			return false, false
		}

		termID = rec.SessionID
		info.TerminalHandle = rec.SessionID
		if rec.Reopened {
			reopenAttempts++
			info.PaneKey = rec.OrcaPaneKey
			info.OrcaSessionID = rec.OrcaSessionID // clear stale UUID from closed tab
		} else {
			if rec.OrcaPaneKey != "" {
				info.PaneKey = rec.OrcaPaneKey
			}
			if rec.OrcaSessionID != "" {
				info.OrcaSessionID = rec.OrcaSessionID
			}
		}
		if rec.OrcaWorktreeID != "" {
			info.WorktreeID = rec.OrcaWorktreeID
		}
		metaMu.Lock()
		sharedPaneKey = info.PaneKey
		sharedWorktreeID = info.WorktreeID
		sharedOrcaSessID = info.OrcaSessionID
		metaMu.Unlock()
		o.mu.Lock()
		o.sessionID = termID
		o.mu.Unlock()
		// Drain any stale queued agent state from the previous closed handle
		select {
		case <-stateCh:
		default:
		}
		if o.isStopped() {
			return false, false
		}
		o.emit(AgentEvent{
			Kind:           EventSessionID,
			SessionID:      termID,
			OrcaPaneKey:    info.PaneKey,
			OrcaSessionID:  info.OrcaSessionID,
			OrcaWorktreeID: info.WorktreeID,
			OrcaResumeCmd:  resumeCmdSnap,
			Reopened:       rec.Reopened,
		})
		consecErrs = 0
		exitedTicks = 0
		if !rec.Reopened {
			emitStep("SYSTEM", "检测到 Orca 终端句柄更新，已自动无感续连："+termID)
			return true, false
		}
		emitStep("SYSTEM", "检测到 Orca 终端已关闭，已自动在 Orca 中重新打开原会话终端："+termID)
		// Stage-2 reopened CLI boots idle at the prompt regardless of whether the closed tab was running or waiting;
		// always pause cleanly (preserving any unresolved checkpoint in SQLite) instead of letting 2 idle ticks wipe
		// the checkpoint and falsely promote the task to StatusReview!
		if !o.isStopped() {
			o.emit(AgentEvent{
				Kind:    EventPaused,
				Phase:   "终端已自动恢复，待继续",
				Summary: "检测到 Orca 终端被关闭，已自动在 Orca 中恢复原会话终端，可随时继续执行。",
			})
		}
		return true, true
	}

	emitWaitingCheckpoint := func(stateKind string) {
		tailForParse := lastTail
		if len(tailForParse) == 0 && lastScreen != "" {
			tailForParse = strings.Split(lastScreen, "\n")
		}
		pq := parseOrcaTerminalQuestion(tailForParse, lastAgentMsg)
		metaMu.Lock()
		resumeCmdSnap := curResumeCmd
		metaMu.Unlock()
		// Enrich with authoritative local transcript (full AI Markdown analysis + untruncated ask_question options/multiSelect)
		wantQIdx := parseQuestionIndexHint(pq.Title, pq.Prompt)
		if tq := extractTranscriptWaitingQuestion(resumeCmdSnap, o.spec.TaskID, wantQIdx); tq.Prompt != "" || tq.Context != "" || len(tq.Options) > 0 {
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
		cpTitle := pq.Title
		if cpTitle == "" {
			if stateKind == "approval" {
				cpTitle = "Orca 会话等待你确认授权"
			} else {
				cpTitle = "Orca 会话等待你回复或确认"
			}
		}
		cpPrompt := pq.Prompt
		if cpPrompt == "" {
			cpPrompt = "Orca 桌面端智能体正在等待你的回复；可直接在下方输入回复，或直接在 Orca 中操作（星舵会自动同步）。"
		}
		cpContext := strings.TrimSpace(pq.Context)
		if cpContext == strings.TrimSpace(cpPrompt) {
			cpContext = ""
		}
		cpKind := "question"
		if stateKind == "approval" || pq.IsApproval {
			cpKind = "permission"
		}
		msFlag := "0"
		if pq.MultiSelect {
			msFlag = "1"
		}
		sig := cpKind + "|" + cpTitle + "|" + cpPrompt + "|" + cpContext + "|" + pq.Command + "|" + msFlag + "|" + strings.Join(pq.Options, "\x1f")
		if !waitingNotified || sig != lastWaitingSig {
			waitingNotified = true
			waitingStateKind = stateKind
			lastWaitingSig = sig
			if activeCPID == "" {
				activeCPID = "cp_" + uuid.NewString()[:8]
			}
			o.emit(AgentEvent{
				Kind: EventCheckpoint,
				Checkpoint: &domain.Checkpoint{
					ID:          activeCPID,
					TaskID:      o.spec.TaskID,
					RunID:       o.spec.RunID,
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
		}
	}

	var steerGuardMs int64
	var steerSentText string
	var steerRetriedEnter bool
	var interruptIdleSince time.Time
	var cancelIdleSince time.Time
	var screenIdleSince time.Time
	turnWatchStartedAt := time.Now()

	// Shared state between the Orca viewport poller and the 20ms zero-subprocess local JSONL fast-lane!
	var screenEmitMu sync.Mutex
	var lastEmittedScreen string
	var latestLiveFrame string
	var latestRawTail []string
	var latestInPicker bool

	isTaskFocused := func() bool {
		return o.spec.IsFocused == nil || o.spec.IsFocused()
	}

	// Independent 20ms zero-subprocess local JSONL transcript fast-lane:
	// `orca.exe terminal read --screen` takes ~150-1200ms per Windows process spawn, whereas `os.Stat` on the
	// local JSONL transcript takes ~0.02ms. Whenever the agent writes a new prompt, tool summary, thought, or
	// reply to JSONL, this goroutine pushes the update in <20ms without waiting for `orca.exe`!
	fastLaneStop := make(chan struct{})
	defer close(fastLaneStop)
	go func() {
		for {
			step := 25 * time.Millisecond
			if !isTaskFocused() {
				step = 150 * time.Millisecond
			}
			t := time.NewTimer(step)
			select {
			case <-o.ctx.Done():
				t.Stop()
				return
			case <-fastLaneStop:
				t.Stop()
				return
			case <-t.C:
			}
			if o.isStopped() {
				return
			}
			screenEmitMu.Lock()
			inPick := latestInPicker
			frameSnap := latestLiveFrame
			screenEmitMu.Unlock()
			if inPick {
				continue
			}
			metaMu.Lock()
			resumeSnap := curResumeCmd
			metaMu.Unlock()
			if resumeSnap == "" {
				resumeSnap = o.spec.OrcaResumeCmd
			}
			fullScr, mHash, dStr, dSafe, changed := PeekCachedOrcaTranscriptDelta(o.ctx, o.spec.TaskID, termID, resumeSnap, frameSnap)
			if !changed || fullScr == "" {
				continue
			}
			screenEmitMu.Lock()
			if latestInPicker || fullScr == lastEmittedScreen {
				screenEmitMu.Unlock()
				continue
			}
			lastEmittedScreen = fullScr
			screenEmitMu.Unlock()
			o.emit(AgentEvent{
				Kind:          EventTermScreen,
				Screen:        fullScr,
				MainHash:      mHash,
				DockScreen:    dStr,
				DockOnlySafe:  dSafe,
				ReplaceScreen: true,
				PrependScroll: false,
			})
		}
	}()

	for {
		if didInitialBackfill {
			var target time.Duration
			minSleep := 40 * time.Millisecond
			focusedNow := isTaskFocused()
			if consecErrs >= 3 {
				// Gentle backoff during transient Orca/CPU hiccups (max 6s, recovers immediately on next success)
				target = time.Duration(min(consecErrs, 4)) * 1500 * time.Millisecond
				minSleep = 500 * time.Millisecond
			} else if fw, ok := o.fastPollWait(); ok {
				// Ultra-responsive interactive refresh after user input (~40ms)
				target = fw
				if target > 45*time.Millisecond {
					target = 45 * time.Millisecond
				}
				minSleep = 16 * time.Millisecond
			} else if !focusedNow {
				// Background unfocused Orca tasks yield process-spawn CPU to the focused terminal
				// (while still streaming instant <150ms JSONL updates via the zero-subprocess fast-lane above!)
				target = 1500 * time.Millisecond
				minSleep = 400 * time.Millisecond
			} else if lastAgentState == "working" || lastAgentState == "running" || time.Since(lastScreenChangeAt) < 12*time.Second {
				// Real-time ~80ms streaming pacing while actively outputting or running
				target = 80 * time.Millisecond
				minSleep = 16 * time.Millisecond
			} else {
				// Responsive 250ms idle/waiting pacing
				target = 250 * time.Millisecond
				minSleep = 40 * time.Millisecond
			}
			wait := target
			if !lastPollStart.IsZero() {
				wait = target - time.Since(lastPollStart)
				if wait < minSleep {
					wait = minSleep
				}
			}
			timer := time.NewTimer(wait)
			select {
			case <-o.ctx.Done():
				timer.Stop()
				return
			case <-o.pollNow:
				timer.Stop()
			case <-timer.C:
			}
		}
		if o.isStopped() {
			return
		}
		// Consume any live steer atomically so Turn 1 finishing later cannot falsely complete Turn 2!
		if steered, obsTs, obsMsg := o.consumeSteerPending(); steered {
			if obsTs > 0 || obsMsg != "" {
				baseUpdatedAt = obsTs
				baseLastMsg = obsMsg
			}
			steerGuardMs, steerSentText = o.steerGuardSnapshot()
			steerRetriedEnter = false
			sawWorking = false
			observedTailChange = false
			doneTicks = 0
			reattachNoPrompt = false
			interruptIdleSince = time.Time{}
			cancelIdleSince = time.Time{}
			screenIdleSince = time.Time{}
			turnWatchStartedAt = time.Now()
			lastScreenChangeAt = time.Now()
		}
		if !didInitialBackfill {
			didInitialBackfill = true
			if !skipFullBackfill {
				bCtx, bCancel := context.WithTimeout(o.ctx, 8*time.Second)
				fullScr, act, stStr, _, bErr := ReadOrcaTerminalFullScreenForTask(bCtx, o.spec.ExecutablePath, termID, o.spec.TaskID, o.spec.OrcaResumeCmd)
				bCancel()
				if bErr == nil && fullScr != "" {
					if strings.EqualFold(stStr, "exited") {
						if recovered, shouldReturn := tryRecoverClosedTerminal(true); recovered {
							if shouldReturn {
								return
							}
							lastPollStart = time.Now()
							continue
						}
						o.emit(AgentEvent{Kind: EventFailed, Error: "Orca 终端会话已关闭且暂未自动恢复，后台将继续尝试恢复连接"})
						return
					}
					inPicker = isOrcaTUIPickerScreen(fullScr)
					initPayload := fullScr
					var initMainHash, initDockScreen string
					var initDockOnlySafe bool
					if !inPicker {
						// Leave accScreen empty so the first viewport --screen frame seeds the main-content baseline
						// without falsely tripping observedTailChange on footer/scrollback differences.
						accScreen = ""
						metaMu.Lock()
						resumeSnap := curResumeCmd
						metaMu.Unlock()
						if resumeSnap == "" {
							resumeSnap = o.spec.OrcaResumeCmd
						}
						ssotCtx, ssotCancel := context.WithTimeout(o.ctx, 2500*time.Millisecond)
						if ssotScr, mHash, dockStr, dockSafe, ok := ResolveOrcaTranscriptScreenParts(ssotCtx, o.spec.ExecutablePath, termID, o.spec.TaskID, resumeSnap, fullScr); ok && ssotScr != "" {
							initPayload = ssotScr
							initMainHash = mHash
							initDockScreen = dockStr
							initDockOnlySafe = dockSafe
							everUsedSSOT = true
						}
						ssotCancel()
					}
					if !inPicker && initMainHash == "" {
						initPayload = CleanOrcaStartupPreamble(initPayload)
					}
					lastScreen = fullScr
					screenEmitMu.Lock()
					lastEmittedScreen = initPayload
					latestLiveFrame = fullScr
					latestInPicker = inPicker
					screenEmitMu.Unlock()
					lastScreenChangeAt = time.Now()
					o.emit(AgentEvent{
						Kind:          EventTermScreen,
						Screen:        initPayload,
						MainHash:      initMainHash,
						DockScreen:    initDockScreen,
						DockOnlySafe:  initDockOnlySafe,
						ReplaceScreen: !inPicker,
						PrependScroll: !inPicker && initMainHash == "",
						Summary:       act,
					})
					lastPollStart = time.Now()
					continue
				}
			}
		}
		lastPollStart = time.Now()
		ctx, cancel := context.WithTimeout(o.ctx, 8*time.Second)
		raw, errOut, err := runOrcaTerminalReadGated(ctx, o.spec.ExecutablePath, termID, isTaskFocused())
		cancel()
		if o.isStopped() {
			return
		}
		// Even if the CLI wrapper returned a non-zero exit or hit timeout during teardown, accept valid JSON stdout!
		resp, parsedOK := parseOrcaTerminalReadResp(raw)
		if !parsedOK {
			detail := formatCmdErrDetail(raw, errOut)
			if err != nil && isOrcaTerminalGoneErr(detail, err) {
				if recovered, shouldReturn := tryRecoverClosedTerminal(false); recovered {
					if shouldReturn {
						return
					}
					continue
				}
				consecErrs++
				if consecErrs >= 2 {
					o.emit(AgentEvent{Kind: EventFailed, Error: "Orca 终端会话已关闭且暂未自动恢复，后台将继续尝试恢复连接"})
					return
				}
				continue
			}
			consecErrs++
			if consecErrs == 3 && !transientWarned {
				transientWarned = true
				emitStep("SYSTEM", "Orca 终端画面读取暂时超时，桌面端任务仍在运行，星舵正在自动重连…")
			}
			// Only give up after ~4-5 minutes of continuous inability to read Orca (45 consecutive failures)
			if consecErrs >= 45 {
				errMsg := detail
				if errMsg == "" && err != nil {
					errMsg = err.Error()
				}
				o.emit(AgentEvent{Kind: EventFailed, Error: "Orca 终端暂时无法读取，后台将继续自动尝试恢复连接：" + truncateLine(errMsg, 160)})
				return
			}
			continue
		}
		if transientWarned {
			transientWarned = false
			emitStep("SYSTEM", "Orca 终端画面连接已恢复")
		}
		consecErrs = 0
		exitCmdFromTail, cliExited := extractOrcaExitedResumeCommand(resp.Result.Terminal.Tail)
		if exitCmdFromTail != "" {
			metaMu.Lock()
			if curResumeCmd == "" {
				curResumeCmd = exitCmdFromTail
			}
			metaMu.Unlock()
		}
		if strings.EqualFold(resp.Result.Terminal.Status, "exited") || cliExited {
			if recovered, shouldReturn := tryRecoverClosedTerminal(true); recovered {
				if shouldReturn {
					return
				}
				continue
			}
			exitedTicks++
			if exitedTicks >= 2 {
				o.emit(AgentEvent{Kind: EventFailed, Error: "Orca 终端会话已退出且暂未自动恢复，后台将继续尝试恢复连接"})
				return
			}
			continue
		}
		exitedTicks = 0
		if len(resp.Result.Terminal.Tail) > 0 {
			lastTail = resp.Result.Terminal.Tail
		}
		if frame := formatOrcaScreen(resp.Result.Terminal.Tail); frame != "" {
			inPicker = isOrcaTUIPickerScreen(frame)
			rawFrameChanged := frame != lastScreen
			// Transcript-First SSOT: whenever a structured local JSONL transcript exists (Antigravity / Claude / Codex),
			// compose conversation body purely from the stat-cached JSONL + single-frame live footer dock (ZERO stitching!).
			var emitPayload string
			var emitMainHash string
			var emitDockScreen string
			var emitDockOnlySafe bool
			var replaceScreen bool
			usedSSOT := false
			if !inPicker {
				metaMu.Lock()
				resumeSnap := curResumeCmd
				metaMu.Unlock()
				if resumeSnap == "" {
					resumeSnap = o.spec.OrcaResumeCmd
				}
				ssotCtx, ssotCancel := context.WithTimeout(o.ctx, 3*time.Second)
				var (
					ssotScr  string
					mHash    string
					dockStr  string
					dockSafe bool
					ok       bool
				)
				if extPath := strings.TrimSpace(o.spec.ExternalTranscriptPath); extPath != "" && resumeSnap == "" {
					cacheKey := strings.TrimSpace(o.spec.TaskID)
					if cacheKey == "" {
						cacheKey = termID
					}
					ssotScr, mHash, dockStr, dockSafe, ok = ResolveOrcaTranscriptScreenByPathParts(ssotCtx, cacheKey, extPath, frame)
				}
				if !ok || ssotScr == "" {
					ssotScr, mHash, dockStr, dockSafe, ok = ResolveOrcaTranscriptScreenParts(ssotCtx, o.spec.ExecutablePath, termID, o.spec.TaskID, resumeSnap, frame)
				}
				if (!ok || ssotScr == "") && strings.TrimSpace(o.spec.ExternalTranscriptPath) != "" {
					cacheKey := strings.TrimSpace(o.spec.TaskID)
					if cacheKey == "" {
						cacheKey = termID
					}
					ssotScr, mHash, dockStr, dockSafe, ok = ResolveOrcaTranscriptScreenByPathParts(ssotCtx, cacheKey, o.spec.ExternalTranscriptPath, frame)
				}
				if ok && ssotScr != "" {
					emitPayload = ssotScr
					emitMainHash = mHash
					emitDockScreen = dockStr
					emitDockOnlySafe = dockSafe
					replaceScreen = true
					usedSSOT = true
					everUsedSSOT = true
				}
				ssotCancel()
			}
			curCursor := resp.Result.Terminal.LatestCursor
			if !inPicker && curCursor.Valid {
				if !usedSSOT && lastLatestCursor > 0 && curCursor.Value > lastLatestCursor+40 && !orcaScreensShareOverlap(lastScreen, frame) {
					dCtx, dCancel := context.WithTimeout(o.ctx, 3*time.Second)
					dRaw, _, _ := runCmdSplitOutput(dCtx, "", "", o.spec.ExecutablePath, "terminal", "read", "--terminal", termID, "--cursor", fmt.Sprintf("%d", lastLatestCursor), "--limit", "1000", "--json")
					dCancel()
					if dResp, dOK := parseOrcaTerminalReadResp(dRaw); dOK && len(dResp.Result.Terminal.Tail) > 0 {
						frame = stitchOrcaHistoryAndScreen(dResp.Result.Terminal.Tail, frame)
					}
				}
				if curCursor.Value > lastLatestCursor {
					lastLatestCursor = curCursor.Value
				}
			}
			if !usedSSOT {
				if !inPicker && everUsedSSOT {
					// Once SSOT transcript streaming is active, never overwrite or stitch a raw viewport frame on a
					// transient transcript read miss/timeout; keep lastEmittedScreen intact for the next tick.
					screenEmitMu.Lock()
					latestLiveFrame = frame
					latestRawTail = append([]string(nil), resp.Result.Terminal.Tail...)
					latestInPicker = false
					screenEmitMu.Unlock()
					lastScreen = frame
					continue
				}
				emitPayload = frame
				if !inPicker {
					emitPayload = CleanOrcaStartupPreamble(frame)
					fMain, _ := splitOrcaScreenFooter(strings.Split(emitPayload, "\n"))
					if linesStartWithCLIBanner(fMain) {
						replaceScreen = true
					}
				}
			}
			screenEmitMu.Lock()
			latestLiveFrame = frame
			latestRawTail = append([]string(nil), resp.Result.Terminal.Tail...)
			latestInPicker = inPicker
			curLastEmitted := lastEmittedScreen
			screenEmitMu.Unlock()
			if rawFrameChanged || emitPayload != curLastEmitted {
				lastScreenChangeAt = time.Now()
				if !inPicker {
					frameMain, _ := splitOrcaScreenFooter(strings.Split(frame, "\n"))
					curMain := strings.Join(frameMain, "\n")
					if accScreen != "" && curMain != accScreen {
						observedTailChange = true
					}
					accScreen = curMain
				}
				lastScreen = frame
				screenEmitMu.Lock()
				shouldEmitNow := emitPayload != lastEmittedScreen
				if shouldEmitNow {
					lastEmittedScreen = emitPayload
				}
				screenEmitMu.Unlock()
				if shouldEmitNow {
					activity := extractOrcaCurrentActivity(resp.Result.Terminal.Tail)
					o.emit(AgentEvent{
						Kind:          EventTermScreen,
						Screen:        emitPayload,
						MainHash:      emitMainHash,
						DockScreen:    emitDockScreen,
						DockOnlySafe:  emitDockOnlySafe,
						ReplaceScreen: replaceScreen,
						PrependScroll: false,
						Summary:       activity,
					})
				}
				if waitingNotified {
					// Immediately refresh waiting checkpoint options when new TUI question lines finish rendering
					emitWaitingCheckpoint(waitingStateKind)
				} else if !inPicker && (lastAgentState == "working" || lastAgentState == "running") {
					// Wake async state reader immediately when a live screen transitions to an interactive question or idle prompt
					if pqProbe := parseOrcaTerminalQuestion(resp.Result.Terminal.Tail, ""); pqProbe.HasInteractiveMenu || pqProbe.IsApproval {
						o.triggerStateWake()
					}
				}
				if !inPicker {
					// Record only genuine new completed milestones in the step timeline (never transient spinner footers!)
					for _, m := range extractOrcaMilestones(resp.Result.Terminal.Tail) {
						if !seenMilestones[m] {
							seenMilestones[m] = true
							emitStep("TOOL", m)
						}
					}
				}
			}

			// Fast interrupt/cancel settlement: Orca's `agent list` often stays stuck in "working" for ~2 minutes
			// after Esc interrupts Antigravity/Claude/Codex CLI (`└ Interrupted · What should Antigravity CLI do instead?`).
			// Detect the settled interrupted-idle screen directly so the stop button and "实时输出中…" clear within <1s!
			if !inPicker && !o.isSendInFlight() && !o.inSteerGrace() {
				cancelRecent := o.cancelRequestedWithin(20 * time.Second)
				tailNow := resp.Result.Terminal.Tail
				if orcaScreenShowsInterruptedIdle(tailNow) && (cancelRecent || sawWorking || observedTailChange || time.Since(turnWatchStartedAt) >= 2500*time.Millisecond) {
					if interruptIdleSince.IsZero() {
						interruptIdleSince = time.Now()
					}
					settleNeed := 1200 * time.Millisecond
					if cancelRecent {
						settleNeed = 350 * time.Millisecond
					}
					if time.Since(interruptIdleSince) >= settleNeed {
						if waitingNotified {
							waitingNotified = false
							waitingStateKind = ""
							activeCPID = ""
							lastWaitingSig = ""
							o.emit(AgentEvent{Kind: EventCheckpointCleared})
						}
						o.setWorkingState(false)
						o.clearCancelRequested()
						o.emit(AgentEvent{Kind: EventPaused, Phase: "已停止本轮，可继续"})
						return
					}
				} else {
					interruptIdleSince = time.Time{}
				}
				// Secondary fallback when user explicitly clicked Stop on a CLI that returned quietly to idle prompt without printing "Interrupted...".
				if cancelRecent && looksLikeTier2IdlePrompt(tailNow) && !orcaScreenShowsLiveExecution(tailNow) && !parseOrcaTerminalQuestion(tailNow, "").HasInteractiveMenu {
					if cancelIdleSince.IsZero() {
						cancelIdleSince = time.Now()
					}
					if time.Since(cancelIdleSince) >= 2200*time.Millisecond {
						if waitingNotified {
							waitingNotified = false
							waitingStateKind = ""
							activeCPID = ""
							lastWaitingSig = ""
							o.emit(AgentEvent{Kind: EventCheckpointCleared})
						}
						o.setWorkingState(false)
						o.clearCancelRequested()
						ClearOrcaRecentPromptSend(termID)
						o.emit(AgentEvent{Kind: EventPaused, Phase: "已停止本轮，可继续"})
						return
					}
				} else {
					cancelIdleSince = time.Time{}
				}
				// Screen-settled completion fallback: Orca's `agent list` occasionally lags or stays stuck in "working"
				// even after the CLI returned cleanly to its idle prompt. Once the screen has been completely quiet and
				// idle (no spinner, no `esc to cancel`, no bg tasks, no interactive menu, empty input box) for >=4.5s
				// after >=4.5s of screen stillness, re-verify on one fresh read and emit EventCompleted so queued
				// follow-up messages drain promptly instead of stranding!
				if !cancelRecent && !waitingNotified && (sawWorking || observedTailChange) &&
					time.Since(turnWatchStartedAt) >= 4500*time.Millisecond &&
					time.Since(lastScreenChangeAt) >= 4500*time.Millisecond &&
					looksLikeTier2IdlePrompt(tailNow) &&
					!orcaScreenShowsLiveExecution(tailNow) &&
					orcaInputBoxDirtyContent(tailNow) == "" {
					pqIdle := parseOrcaTerminalQuestion(tailNow, "")
					if !pqIdle.HasInteractiveMenu && !pqIdle.IsApproval && !pqIdle.InWriteInMode {
						if screenIdleSince.IsZero() {
							screenIdleSince = time.Now()
						}
						if time.Since(screenIdleSince) >= 4500*time.Millisecond {
							stillIdle := true
							finalTail := tailNow
							if !o.isStopped() {
								fCtx, fCancel := context.WithTimeout(o.ctx, 3*time.Second)
								fRaw, _, fErr := runCmdSplitOutput(fCtx, "", "", o.spec.ExecutablePath, "terminal", "read", "--terminal", termID, "--screen", "--json")
								fCancel()
								if fErr == nil {
									if fResp, fOK := parseOrcaTerminalReadResp(fRaw); fOK && len(fResp.Result.Terminal.Tail) > 0 {
										fTail := fResp.Result.Terminal.Tail
										if orcaScreenShowsLiveExecution(fTail) || !looksLikeTier2IdlePrompt(fTail) || orcaInputBoxDirtyContent(fTail) != "" {
											stillIdle = false
										} else {
											finalTail = fTail
											if finalFrame := formatOrcaScreen(fTail); finalFrame != "" && !isOrcaTUIPickerScreen(finalFrame) && finalFrame != lastScreen {
												lastScreen = finalFrame
												o.emit(AgentEvent{
													Kind:    EventTermScreen,
													Screen:  finalFrame,
													Summary: extractOrcaCurrentActivity(fTail),
												})
											}
										}
									}
								}
							}
							if !stillIdle || o.isSendInFlight() || o.inSteerGrace() || o.isStopped() {
								screenIdleSince = time.Time{}
							} else {
								o.setWorkingState(false)
								ClearOrcaRecentPromptSend(termID)
								metaMu.Lock()
								resumeCmdFinal := curResumeCmd
								osidFinal := info.OrcaSessionID
								metaMu.Unlock()
								if resumeCmdFinal == "" {
									if scrCmd := ExtractOrcaScreenResumeCommand(lastScreen); scrCmd != "" {
										resumeCmdFinal = scrCmd
										metaMu.Lock()
										curResumeCmd = scrCmd
										metaMu.Unlock()
										o.emit(AgentEvent{Kind: EventSessionID, OrcaResumeCmd: scrCmd})
									} else if !o.isStopped() {
										fCtx, fCancel := context.WithTimeout(o.ctx, 4*time.Second)
										if cmd := normalizeOrcaResumeCommand(searchOrcaResumeCommand(fCtx, o.spec.ExecutablePath, osidFinal, o.spec.TaskID, o.spec.TaskTitle, o.spec.WorkDir, nil)); cmd != "" {
											resumeCmdFinal = cmd
											metaMu.Lock()
											curResumeCmd = cmd
											metaMu.Unlock()
											o.emit(AgentEvent{Kind: EventSessionID, OrcaResumeCmd: cmd})
										}
										fCancel()
									}
								}
								if !o.isStopped() && !isOrcaTUIPickerScreen(lastScreen) && (resumeCmdFinal != "" || strings.TrimSpace(o.spec.TaskID) != "" || strings.TrimSpace(o.spec.ExternalTranscriptPath) != "") {
									tCtx, tCancel := context.WithTimeout(o.ctx, 4*time.Second)
									var (
										reconciled string
										ok         bool
									)
									if extPath := strings.TrimSpace(o.spec.ExternalTranscriptPath); extPath != "" && resumeCmdFinal == "" {
										reconciled, ok = ResolveOrcaTranscriptScreenByPath(tCtx, o.spec.TaskID, extPath, lastScreen)
									}
									if !ok || reconciled == "" {
										reconciled, ok = ResolveOrcaTranscriptScreen(tCtx, o.spec.ExecutablePath, termID, o.spec.TaskID, resumeCmdFinal, lastScreen)
									}
									if (!ok || reconciled == "") && strings.TrimSpace(o.spec.ExternalTranscriptPath) != "" {
										reconciled, ok = ResolveOrcaTranscriptScreenByPath(tCtx, o.spec.TaskID, o.spec.ExternalTranscriptPath, lastScreen)
									}
									tCancel()
									screenEmitMu.Lock()
									changedFinal := ok && reconciled != "" && reconciled != lastEmittedScreen
									if changedFinal {
										lastEmittedScreen = reconciled
									}
									screenEmitMu.Unlock()
									if changedFinal {
										o.emit(AgentEvent{
											Kind:          EventTermScreen,
											Screen:        reconciled,
											ReplaceScreen: true,
											PrependScroll: false,
											Summary:       extractOrcaCurrentActivity(finalTail),
										})
									}
								}
								if o.isStopped() || o.isSendInFlight() || o.inSteerGrace() {
									screenIdleSince = time.Time{}
									continue
								}
								sum := truncateMarkdown(lastAgentMsg, 16000)
								if sum == "" {
									sum = extractCleanTailSummary(finalTail)
								}
								if sum == "" {
									sum = "Orca 桌面端本轮执行已完成（会话标签页保持打开，可随时切回 Orca 继续对话）。"
								}
								o.emit(AgentEvent{Kind: EventCompleted, Summary: sum})
								return
							}
						}
					} else {
						screenIdleSince = time.Time{}
					}
				} else {
					screenIdleSince = time.Time{}
				}
			} else {
				interruptIdleSince = time.Time{}
				cancelIdleSince = time.Time{}
				screenIdleSince = time.Time{}
			}
		}

		// Non-blocking consumption of latest async agent state (zero CLI blocking on the screen loop!)
		select {
		case st := <-stateCh:
			if st.Found && st.ExactMatch {
				metaMu.Lock()
				if info.PaneKey == "" && sharedPaneKey != "" {
					info.PaneKey = sharedPaneKey
				}
				if info.WorktreeID == "" && sharedWorktreeID != "" {
					info.WorktreeID = sharedWorktreeID
				}
				metaMu.Unlock()
				lastAgentState = st.State
				o.mu.Lock()
				o.lastObsUpdatedAt = st.UpdatedAt
				o.lastObsMsg = st.LastAssistantMessage
				o.mu.Unlock()
				if st.OrcaSessionID != "" && info.OrcaSessionID == "" {
					info.OrcaSessionID = st.OrcaSessionID
					o.emit(AgentEvent{
						Kind:           EventSessionID,
						SessionID:      termID,
						OrcaPaneKey:    info.PaneKey,
						OrcaSessionID:  info.OrcaSessionID,
						OrcaWorktreeID: info.WorktreeID,
					})
				}
				if st.LastAssistantMessage != "" && st.LastAssistantMessage != lastAgentMsg {
					lastAgentMsg = st.LastAssistantMessage
					emitStep("OUT", truncateMarkdown(lastAgentMsg, 16000))
					maybeDiscoverResumeCmd(false)
				}
				switch st.State {
				case "working", "running":
					o.setWorkingState(true)
					sawWorking = true
					doneTicks = 0
					nonWaitingTicks = 0
					if steerGuardMs > 0 && st.UpdatedAt >= steerGuardMs {
						// Agent confirmed active work AFTER our follow-up send: clear steer guard so fast replies complete promptly!
						steerGuardMs = 0
						steerSentText = ""
					}
					if waitingNotified {
						waitingNotified = false
						waitingStateKind = ""
						activeCPID = ""
						lastWaitingSig = ""
						o.emit(AgentEvent{Kind: EventCheckpointCleared})
					}
					o.emit(AgentEvent{Kind: EventHeartbeat})
					maybeDiscoverResumeCmd(false)
				case "waiting", "needs_input", "approval":
					o.setWorkingState(false)
					sawWorking = true
					doneTicks = 0
					nonWaitingTicks = 0
					emitWaitingCheckpoint(st.State)
					maybeDiscoverResumeCmd(false)
				case "failed", "error":
					o.setWorkingState(false)
					if waitingNotified {
						waitingNotified = false
						waitingStateKind = ""
						activeCPID = ""
						lastWaitingSig = ""
						o.emit(AgentEvent{Kind: EventCheckpointCleared})
					}
					errSummary := truncateLine(lastAgentMsg, 220)
					if errSummary == "" {
						errSummary = "Orca 桌面端智能体执行异常"
					}
					o.emit(AgentEvent{Kind: EventFailed, Error: errSummary})
					return
				case "done", "idle", "completed":
					screenEmitMu.Lock()
					curRawTail := latestRawTail
					curLiveFrame := latestLiveFrame
					screenEmitMu.Unlock()
					liveExecNow := false
					if len(curRawTail) > 0 {
						liveExecNow = orcaScreenShowsLiveExecution(curRawTail)
					} else if curLiveFrame != "" {
						liveExecNow = orcaScreenShowsLiveExecution(strings.Split(curLiveFrame, "\n"))
					}
					if liveExecNow {
						// Live terminal screen unmistakably shows active execution (`esc to cancel`, Braille spinner,
						// `Running command...`, `○ Running (...)`, or queued `▸` messages) even though `orca agent list`
						// reported a stale `"done"`: keep watching and never prematurely flip the task to StatusReview!
						o.setWorkingState(true)
						sawWorking = true
						doneTicks = 0
						nonWaitingTicks = 0
						o.emit(AgentEvent{Kind: EventHeartbeat})
						continue
					}
					o.setWorkingState(false)
					msgNotStale := st.UpdatedAt == 0 || baseUpdatedAt == 0 || st.UpdatedAt >= baseUpdatedAt
					fastAdvanced := (st.UpdatedAt > baseUpdatedAt) || (msgNotStale && lastAgentMsg != "" && lastAgentMsg != baseLastMsg)
					if inPicker || o.isSendInFlight() || (o.inSteerGrace() && !sawWorking && !fastAdvanced) {
						doneTicks = 0
						nonWaitingTicks = 0
						continue
					}
					if !o.inSteerGrace() && steerGuardMs > 0 {
						steerGuardMs = 0
						steerSentText = ""
					}
					// If a follow-up prompt was just sent while Turn 1 was still running, Turn 1 finishing seconds later
					// must NOT prematurely exit watchTerminal (and if Send #2 is sitting unsubmitted in the composer box,
					// press Enter once automatically via sendMu so Turn 2 actually starts!).
					if o.inSteerGrace() && steerGuardMs > 0 {
						ageMs := time.Now().UnixMilli() - steerGuardMs
						if !steerRetriedEnter && steerSentText != "" && ageMs >= 400 {
							steerRetriedEnter = true // latch so we never spam extra subprocesses on every done tick!
							pCtx, pCancel := context.WithTimeout(o.ctx, 2500*time.Millisecond)
							pRaw, _, pErr := runCmdSplitOutput(pCtx, "", "", o.spec.ExecutablePath, "terminal", "read", "--terminal", termID, "--screen", "--json")
							pCancel()
							if pErr == nil {
								if pResp, pOK := parseOrcaTerminalReadResp(pRaw); pOK && len(pResp.Result.Terminal.Tail) > 0 {
									if dirty := orcaInputBoxDirtyContent(pResp.Result.Terminal.Tail); dirty != "" && orcaDirtyMatchesSent(dirty, steerSentText) {
										o.extendSteerGrace(12 * time.Second)
										o.sendMu.Lock()
										eCtx, eCancel := context.WithTimeout(o.ctx, 4*time.Second)
										_, _, _ = runCmdSplitOutput(eCtx, "", "", o.spec.ExecutablePath, "terminal", "send", "--terminal", termID, "--text", "\r", "--json")
										eCancel()
										o.sendMu.Unlock()
										doneTicks = 0
										nonWaitingTicks = 0
										o.triggerFastRefresh()
										continue
									}
								}
							}
						}
						if ageMs < 3500 || (st.UpdatedAt > 0 && st.UpdatedAt < steerGuardMs) {
							doneTicks = 0
							nonWaitingTicks = 0
							continue
						}
					}
					nonWaitingTicks++
					if waitingNotified && nonWaitingTicks >= 2 {
						waitingNotified = false
						waitingStateKind = ""
						activeCPID = ""
						lastWaitingSig = ""
						o.emit(AgentEvent{Kind: EventCheckpointCleared})
					}
					doneTicks++
					if (sawWorking && doneTicks >= 2) || (reattachNoPrompt && doneTicks >= 2) || (fastAdvanced && doneTicks >= 2) || (observedTailChange && doneTicks >= 3) {
						// Capture one final live viewport frame right before completing so trailing streamed lines
						// and spinner teardown (e.g. `Working...` -> idle prompt) are never missed when freezing!
						if !o.isStopped() {
							fScrCtx, fScrCancel := context.WithTimeout(o.ctx, 3*time.Second)
							fRaw, _, _ := runCmdSplitOutput(fScrCtx, "", "", o.spec.ExecutablePath, "terminal", "read", "--terminal", termID, "--screen", "--json")
							fScrCancel()
							if fResp, fOK := parseOrcaTerminalReadResp(fRaw); fOK && len(fResp.Result.Terminal.Tail) > 0 {
								if orcaScreenShowsLiveExecution(fResp.Result.Terminal.Tail) {
									// Final fresh `--screen` read right before completing caught active execution
									// (`esc to cancel` / `Running command...` / spinner / queued follow-up): abort completion!
									o.setWorkingState(true)
									sawWorking = true
									doneTicks = 0
									nonWaitingTicks = 0
									o.emit(AgentEvent{Kind: EventHeartbeat})
									continue
								}
								if finalFrame := formatOrcaScreen(fResp.Result.Terminal.Tail); finalFrame != "" && !isOrcaTUIPickerScreen(finalFrame) {
									curCursor := fResp.Result.Terminal.LatestCursor
									if curCursor.Valid && lastLatestCursor > 0 && curCursor.Value > lastLatestCursor+40 && !orcaScreensShareOverlap(lastScreen, finalFrame) {
										dCtx, dCancel := context.WithTimeout(o.ctx, 3*time.Second)
										dRaw, _, _ := runCmdSplitOutput(dCtx, "", "", o.spec.ExecutablePath, "terminal", "read", "--terminal", termID, "--cursor", fmt.Sprintf("%d", lastLatestCursor), "--limit", "1000", "--json")
										dCancel()
										if dResp, dOK := parseOrcaTerminalReadResp(dRaw); dOK && len(dResp.Result.Terminal.Tail) > 0 {
											finalFrame = stitchOrcaHistoryAndScreen(dResp.Result.Terminal.Tail, finalFrame)
										}
									}
									if finalFrame != lastScreen {
										lastScreen = finalFrame
										o.emit(AgentEvent{
											Kind:    EventTermScreen,
											Screen:  finalFrame,
											Summary: extractOrcaCurrentActivity(fResp.Result.Terminal.Tail),
										})
									}
								}
							}
						}
						// Best-effort synchronous resumeCmd lookup before completing if still missing (so closing later always recovers!)
						metaMu.Lock()
						resumeCmdFinal := curResumeCmd
						osidFinal := info.OrcaSessionID
						metaMu.Unlock()
						if resumeCmdFinal == "" && !o.isStopped() {
							fCtx, fCancel := context.WithTimeout(o.ctx, 4*time.Second)
							if cmd := normalizeOrcaResumeCommand(searchOrcaResumeCommand(fCtx, o.spec.ExecutablePath, osidFinal, o.spec.TaskID, o.spec.TaskTitle, o.spec.WorkDir, nil)); cmd != "" {
								resumeCmdFinal = cmd
								metaMu.Lock()
								curResumeCmd = cmd
								metaMu.Unlock()
								o.emit(AgentEvent{Kind: EventSessionID, OrcaResumeCmd: cmd})
							}
							fCancel()
						}
						// Final SSOT reconciliation with the authoritative local transcript (when available) so the completed
						// turn always ends cleanly from pure JSONL + live dock with zero stitching artifacts.
						if !o.isStopped() && !isOrcaTUIPickerScreen(lastScreen) && (resumeCmdFinal != "" || strings.TrimSpace(o.spec.TaskID) != "") {
							tCtx, tCancel := context.WithTimeout(o.ctx, 4*time.Second)
							reconciled, ok := ResolveOrcaTranscriptScreen(tCtx, o.spec.ExecutablePath, termID, o.spec.TaskID, resumeCmdFinal, lastScreen)
							tCancel()
							screenEmitMu.Lock()
							changedFinal := ok && reconciled != "" && reconciled != lastEmittedScreen
							if changedFinal {
								lastEmittedScreen = reconciled
							}
							screenEmitMu.Unlock()
							if changedFinal {
								o.emit(AgentEvent{
									Kind:          EventTermScreen,
									Screen:        reconciled,
									ReplaceScreen: true,
									PrependScroll: false,
									Summary:       extractOrcaCurrentActivity(lastTail),
								})
							}
						}
						sum := truncateMarkdown(lastAgentMsg, 16000)
						if sum == "" {
							sum = "Orca 桌面端本轮执行已完成（会话标签页保持打开，可随时切回 Orca 继续对话）。"
						}
						ClearOrcaRecentPromptSend(termID)
						o.emit(AgentEvent{Kind: EventCompleted, Summary: sum})
						return
					}
				}
			}
		default:
		}
	}
}

// Separate focused and background Orca read semaphores so hung background `orca.exe` reads
// can NEVER saturate the pool and starve the user's currently focused terminal!
var (
	orcaFocusedReadSem    = make(chan struct{}, 1)
	orcaBackgroundReadSem = make(chan struct{}, 1)
)

func runOrcaTerminalReadGated(ctx context.Context, exePath, termID string, focused bool) ([]byte, []byte, error) {
	sem := orcaBackgroundReadSem
	if focused {
		sem = orcaFocusedReadSem
	}
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	return runCmdSplitOutput(ctx, "", "", exePath, "terminal", "read", "--terminal", termID, "--screen", "--json")
}

type orcaParsedQuestion struct {
	Title              string
	Prompt             string
	Context            string
	Command            string
	Options            []string
	OptionNums         []int
	HasInteractiveMenu bool
	MultiSelect        bool
	IsApproval         bool
	CursorIndex        int          // 1-based index of currently highlighted menu item
	Checked            map[int]bool // 1-based indices already toggled [x]
	WriteInIndex       int          // 1-based index of "Write-in..." / "Other..." item if present
	InWriteInMode      bool         // true when "Your answer:" input line is already open
}

var (
	orcaQuestionHeaderRe = regexp.MustCompile(`(?i)^\s*(?:Question\s+(\d+/\d+)\s*[:：]\s*(.+)|\?\s+(.+))$`)
	orcaCheckboxOptionRe = regexp.MustCompile(`^\s*([>❯▶]?)\s*(\d+)\.\s*\[([ xX✓✔]?)\]\s*(.+)$`)
	orcaNumberedOptionRe = regexp.MustCompile(`^\s*([>❯▶]?)\s*(\d+)\.\s+(.+)$`)
	orcaWriteInOptionRe  = regexp.MustCompile(`(?i)^(?:write-?in|other|type\s+something|custom|自定义|其他输入)`)
	orcaNavFooterRe      = regexp.MustCompile(`(?i)(?:^esc\s+to\s+cancel|↑/↓\s*navigate|space\s+toggle|enter\s+submit|enter\s+to\s+select|esc\s+back|esc\s+skip)`)
	orcaFooterNoiseRe    = regexp.MustCompile(`(?i)(?:^esc\s+to\s+cancel|↑/↓\s*navigate|space\s+toggle|enter\s+submit|enter\s+to\s+select|esc\s+back|esc\s+skip|剩余\s*[│|]|^|bypass\s+permissions|shift\+tab|context\s+left|auto\s*·\s*|\?\s*for\s+shortcuts|esc\s+to\s+interrupt|press\s+up\s+to\s+edit|ctrl\+c\s+to|tab\s+to\s+)`)
	orcaIdlePromptLineRe = regexp.MustCompile(`^\s*(?:[>❯›]\s*(?:$|Type a message|Ask anything|Message |Send a message|Try\s+")|PS\s+[A-Za-z]:\\[^>]*>\s*$|[^\s]+[%$]\s*$)`)
	orcaANSIRe           = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)
	orcaDividerLineRe    = regexp.MustCompile(`^[\s─━═\-─_]{6,}$`)
)

var questionRatioHintRe = regexp.MustCompile(`(?i)Question\s+(\d+)\s*/\s*(\d+)`)

func parseQuestionIndexHint(title, prompt string) int {
	for _, s := range []string{title, prompt} {
		if m := questionRatioHintRe.FindStringSubmatch(s); len(m) >= 3 {
			if n, err := strconv.Atoi(m[1]); err == nil && n >= 1 {
				return n - 1
			}
		}
	}
	return 0
}

// extractTranscriptWaitingQuestion reads the tail of the authoritative local Antigravity or Claude Code
// transcript JSONL (0-2ms) to recover the full AI Markdown analysis and untruncated ask_question prompt/options.
func extractTranscriptWaitingQuestion(resumeCmd, taskID string, wantQIdx int) orcaParsedQuestion {
	var res orcaParsedQuestion
	if wantQIdx < 0 {
		wantQIdx = 0
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return res
	}
	var candPath string
	if m := orcaResumeConvUUIDRe.FindStringSubmatch(strings.TrimSpace(resumeCmd)); len(m) >= 2 {
		convUUID := strings.TrimSpace(m[1])
		for _, fname := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
			p := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convUUID, ".system_generated", "logs", fname)
			if fi, sErr := os.Stat(p); sErr == nil && !fi.IsDir() && fi.Size() > 0 {
				if taskID != "" && transcriptOwnedByDifferentTask(p, "", taskID) {
					break
				}
				candPath = p
				break
			}
		}
		if candPath == "" {
			if matches, gErr := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", convUUID+".jsonl")); gErr == nil {
				for _, p := range matches {
					if fi, sErr := os.Stat(p); sErr == nil && !fi.IsDir() && fi.Size() > 0 {
						if taskID != "" && transcriptOwnedByDifferentTask(p, "", taskID) {
							continue
						}
						candPath = p
						break
					}
				}
			}
		}
	}
	if candPath == "" {
		return res
	}
	return extractTranscriptWaitingQuestionFromFile(candPath, wantQIdx)
}

type transcriptWaitingQCacheEntry struct {
	size    int64
	modUnix int64
	result  orcaParsedQuestion
}

var (
	transcriptWaitingQCacheMu sync.RWMutex
	transcriptWaitingQCache   = map[string]transcriptWaitingQCacheEntry{}
)

// extractTranscriptWaitingQuestionFromFile reads the tail of a known Antigravity or Claude Code JSONL
// transcript file (0-2ms) to recover full AI Markdown analysis and untruncated ask_question prompt/options.
func extractTranscriptWaitingQuestionFromFile(candPath string, wantQIdx int) orcaParsedQuestion {
	var res orcaParsedQuestion
	candPath = strings.TrimSpace(candPath)
	if candPath == "" {
		return res
	}
	candPath = upgradeToFullTranscriptPath(candPath)
	if wantQIdx < 0 {
		wantQIdx = 0
	}
	cacheKey := candPath + "\x00" + strconv.Itoa(wantQIdx)
	var statSz, statMod int64
	if fi, sErr := os.Stat(candPath); sErr == nil && !fi.IsDir() {
		statSz = fi.Size()
		statMod = fi.ModTime().UnixNano()
		transcriptWaitingQCacheMu.RLock()
		if ent, ok := transcriptWaitingQCache[cacheKey]; ok && ent.size == statSz && ent.modUnix == statMod {
			cached := ent.result
			if len(cached.Options) > 0 {
				cached.Options = append([]string(nil), cached.Options...)
			}
			transcriptWaitingQCacheMu.RUnlock()
			return cached
		}
		transcriptWaitingQCacheMu.RUnlock()
	}
	f, err := os.Open(candPath)
	if err != nil {
		return res
	}
	defer f.Close()
	const tailWindow = 512 * 1024
	var r io.Reader = f
	if fi, sErr := f.Stat(); sErr == nil {
		statSz = fi.Size()
		statMod = fi.ModTime().UnixNano()
		if fi.Size() > tailWindow {
			if _, seekErr := f.Seek(-tailWindow, io.SeekEnd); seekErr == nil {
				br := bufio.NewReaderSize(f, 32*1024)
				_, _ = br.ReadBytes('\n')
				r = br
			}
		}
	}
	var lastAssistantTexts []string
	var lastQuestion string
	var lastOptions []string
	var lastMulti bool
	var lastQRatio string
	clearQuestion := func() {
		lastQuestion = ""
		lastOptions = nil
		lastMulti = false
		lastQRatio = ""
	}
	applyAskArgs := func(argsMap map[string]any) {
		if argsMap == nil {
			return
		}
		var qs []any
		switch rawQ := argsMap["questions"].(type) {
		case []any:
			qs = rawQ
		case string:
			_ = json.Unmarshal([]byte(rawQ), &qs)
		}
		if len(qs) == 0 {
			return
		}
		pickIdx := wantQIdx
		if pickIdx < 0 || pickIdx >= len(qs) {
			pickIdx = 0
		}
		if qItem, ok := qs[pickIdx].(map[string]any); ok {
			qStr, _ := qItem["question"].(string)
			qStr = strings.TrimSpace(qStr)
			if qStr != "" {
				lastQuestion = qStr
				lastQRatio = fmt.Sprintf("%d/%d", pickIdx+1, len(qs))
			}
			lastMulti = false
			if ms, ok := qItem["is_multi_select"].(bool); ok {
				lastMulti = ms
			} else if ms, ok := qItem["multiSelect"].(bool); ok {
				lastMulti = ms
			}
			var opts []string
			if rawOpts, ok := qItem["options"].([]any); ok {
				for _, ro := range rawOpts {
					switch v := ro.(type) {
					case string:
						if s := strings.TrimSpace(v); s != "" {
							opts = append(opts, s)
						}
					case map[string]any:
						lbl, _ := v["label"].(string)
						desc, _ := v["description"].(string)
						lbl = strings.TrimSpace(lbl)
						desc = strings.TrimSpace(desc)
						if lbl != "" && desc != "" {
							opts = append(opts, lbl+" — "+desc)
						} else if lbl != "" {
							opts = append(opts, lbl)
						}
					}
				}
			}
			lastOptions = opts
		}
	}
	readLinesBoundedWhile(r, 2*1024*1024, func(rawLine string) bool {
		line := bytes.TrimSpace([]byte(rawLine))
		if len(line) == 0 {
			return true
		}
		var ev map[string]any
		if json.Unmarshal(line, &ev) != nil {
			return true
		}
		evType, _ := ev["type"].(string)
		switch evType {
		case "USER_INPUT":
			body := extractUserRequestBody(fmt.Sprint(ev["content"]))
			if !isTranscriptSystemWrapperOnly(body) {
				lastAssistantTexts = nil
				clearQuestion()
			}
		case "TOOL_RESPONSE", "TOOL_RESULT":
			clearQuestion()
		case "PLANNER_RESPONSE":
			clearQuestion()
			if txt, _ := ev["content"].(string); strings.TrimSpace(txt) != "" {
				lastAssistantTexts = append(lastAssistantTexts, strings.TrimSpace(txt))
				if len(lastAssistantTexts) > 3 {
					lastAssistantTexts = lastAssistantTexts[len(lastAssistantTexts)-3:]
				}
			}
			if tcs, ok := ev["tool_calls"].([]any); ok {
				for _, tc := range tcs {
					m, _ := tc.(map[string]any)
					name, _ := m["name"].(string)
					if name != "ask_question" && name != "AskUserQuestion" {
						continue
					}
					var argsMap map[string]any
					switch a := m["args"].(type) {
					case map[string]any:
						argsMap = a
					case string:
						_ = json.Unmarshal([]byte(a), &argsMap)
					}
					applyAskArgs(argsMap)
				}
			}
		case "user", "assistant":
			msg, _ := ev["message"].(map[string]any)
			if msg == nil {
				return true
			}
			role, _ := msg["role"].(string)
			if role == "" {
				role = evType
			}
			if role == "user" {
				clearQuestion()
				hasToolRes := false
				hasUserText := false
				switch c := msg["content"].(type) {
				case string:
					if !isTranscriptSystemWrapperOnly(extractUserRequestBody(c)) {
						hasUserText = true
					}
				case []any:
					for _, blk := range c {
						bm, _ := blk.(map[string]any)
						bt, _ := bm["type"].(string)
						if bt == "tool_result" {
							hasToolRes = true
						} else if bt == "text" {
							if tx, _ := bm["text"].(string); !isTranscriptSystemWrapperOnly(extractUserRequestBody(tx)) {
								hasUserText = true
							}
						}
					}
				}
				if hasUserText && !hasToolRes {
					lastAssistantTexts = nil
				}
			} else if role == "assistant" {
				clearQuestion()
				switch c := msg["content"].(type) {
				case string:
					if strings.TrimSpace(c) != "" {
						lastAssistantTexts = append(lastAssistantTexts, strings.TrimSpace(c))
					}
				case []any:
					var texts []string
					for _, blk := range c {
						bm, _ := blk.(map[string]any)
						bt, _ := bm["type"].(string)
						if bt == "text" {
							if tx, _ := bm["text"].(string); strings.TrimSpace(tx) != "" {
								texts = append(texts, strings.TrimSpace(tx))
							}
						} else if bt == "tool_use" {
							tn, _ := bm["name"].(string)
							if tn == "AskUserQuestion" || tn == "ask_question" {
								if inp, ok := bm["input"].(map[string]any); ok {
									applyAskArgs(inp)
								}
							}
						}
					}
					if len(texts) > 0 {
						lastAssistantTexts = append(lastAssistantTexts, strings.Join(texts, "\n\n"))
					}
				}
				if len(lastAssistantTexts) > 3 {
					lastAssistantTexts = lastAssistantTexts[len(lastAssistantTexts)-3:]
				}
			}
		}
		return true
	})
	if len(lastAssistantTexts) > 0 {
		res.Context = truncateMarkdown(strings.Join(lastAssistantTexts, "\n\n"), 12000)
	}
	if lastQuestion != "" {
		if lastQRatio != "" {
			res.Title = fmt.Sprintf("Orca 提问（Question %s）", lastQRatio)
			res.Prompt = fmt.Sprintf("**Question %s**：%s", lastQRatio, lastQuestion)
		} else {
			res.Prompt = lastQuestion
		}
		res.Options = lastOptions
		res.MultiSelect = lastMulti
	}
	if statSz > 0 {
		stored := res
		if len(stored.Options) > 0 {
			stored.Options = append([]string(nil), stored.Options...)
		}
		transcriptWaitingQCacheMu.Lock()
		if len(transcriptWaitingQCache) >= 32 {
			clear(transcriptWaitingQCache)
		}
		transcriptWaitingQCache[cacheKey] = transcriptWaitingQCacheEntry{
			size:    statSz,
			modUnix: statMod,
			result:  stored,
		}
		transcriptWaitingQCacheMu.Unlock()
	}
	return res
}

// parseOrcaTerminalQuestion extracts the live question prompt, AI pre-question context, interactive
// numbered/checkbox options, approval command, cursor position, and Write-in state from an Orca terminal screen.
func parseOrcaTerminalQuestion(tail []string, lastAssistantMsg string) orcaParsedQuestion {
	res := orcaParsedQuestion{Checked: map[int]bool{}}
	if msg := strings.TrimSpace(lastAssistantMsg); msg != "" {
		res.Context = truncateMarkdown(msg, 12000)
	}
	if len(tail) == 0 {
		if res.Context != "" {
			res.Prompt = truncateMarkdown(res.Context, 2000)
		}
		return res
	}
	// Keep up to 80 trailing lines so both the full pre-question AI analysis and multi-line interactive menus are captured.
	if len(tail) > 80 {
		tail = tail[len(tail)-80:]
	}

	// Normalize lines & detect interactive footer hints vs bare idle chat prompt
	cleaned := make([]string, 0, len(tail))
	hasNavFooter := false
	idlePromptIdx := -1
	for _, raw := range tail {
		ln := strings.TrimRight(orcaAnsiRe.ReplaceAllString(raw, ""), " \t\r")
		tr := strings.TrimSpace(ln)
		low := strings.ToLower(tr)
		if orcaNavFooterRe.MatchString(tr) {
			hasNavFooter = true
		}
		if strings.Contains(low, "space toggle") || strings.Contains(low, "space to toggle") {
			res.MultiSelect = true
		}
		if strings.HasPrefix(low, "your answer:") || strings.HasPrefix(low, "your answer：") {
			res.InWriteInMode = true
			hasNavFooter = true
		}
		if orcaIdlePromptLineRe.MatchString(ln) {
			idlePromptIdx = len(cleaned)
		}
		cleaned = append(cleaned, ln)
	}

	// If the bottom of the terminal is sitting cleanly at an idle chat input box (`>` / `❯`) with no active
	// interactive TUI footer/write-in bar, this turn is finished prose — never mistake numbered markdown lists for a menu!
	if idlePromptIdx >= 0 && !hasNavFooter && !res.InWriteInMode {
		hasContentAfterIdle := false
		for i := idlePromptIdx + 1; i < len(cleaned); i++ {
			tr := strings.TrimSpace(cleaned[i])
			if tr == "" || orcaFooterNoiseRe.MatchString(tr) || orcaDividerLineRe.MatchString(tr) {
				continue
			}
			hasContentAfterIdle = true
			break
		}
		if !hasContentAfterIdle || idlePromptIdx >= len(cleaned)-5 {
			if res.Context != "" {
				res.Prompt = truncateMarkdown(res.Context, 2000)
			}
			return res
		}
	}

	// Scan backwards to find the most recent interactive Question/Approval block near the bottom of the screen
	qIdx := -1
	qRatio := ""
	qText := ""
	minQScan := max(0, len(cleaned)-44)
	for i := len(cleaned) - 1; i >= minQScan; i-- {
		tr := strings.TrimSpace(cleaned[i])
		if tr == "" || orcaFooterNoiseRe.MatchString(tr) || orcaDividerLineRe.MatchString(tr) {
			continue
		}
		if m := orcaQuestionHeaderRe.FindStringSubmatch(tr); len(m) == 4 {
			if m[1] != "" {
				qIdx = i
				qRatio = m[1]
				qText = strings.TrimSpace(m[2])
				break
			}
			// Prefer `Question 1/1:` over `? ...` if a `Question X/Y:` appears right below it
			if qIdx == -1 {
				qIdx = i
				qText = strings.TrimSpace(m[3])
			}
		}
		// Approval / permission prompt line (strict short-line match so ordinary prose mentioning "Allow" never triggers)
		if qIdx == -1 && len([]rune(tr)) <= 120 {
			isApprovalPrompt := strings.Contains(tr, "Do you want to") ||
				strings.Contains(tr, "[Y/n]") || strings.Contains(tr, "[y/N]") ||
				((strings.HasPrefix(tr, "Allow ") || strings.HasPrefix(tr, "Approve ") || strings.HasPrefix(tr, "确认执行")) &&
					(strings.HasSuffix(tr, "?") || strings.HasSuffix(tr, "？") || hasNavFooter))
			if isApprovalPrompt {
				qIdx = i
				qText = tr
				res.IsApproval = true
			}
		}
	}

	// Parse numbered options following qIdx (or near the bottom if no explicit Question header was matched)
	optStart := qIdx + 1
	if qIdx < 0 {
		optStart = len(cleaned) - 18
		if optStart < 0 {
			optStart = 0
		}
	}

	type parsedOpt struct {
		num     int
		text    string
		cursor  bool
		checked bool
		isBox   bool
	}
	var opts []parsedOpt
	var qExtraLines []string
	for i := optStart; i < len(cleaned); i++ {
		ln := cleaned[i]
		tr := strings.TrimSpace(ln)
		if tr == "" {
			continue
		}
		if orcaFooterNoiseRe.MatchString(tr) || orcaDividerLineRe.MatchString(tr) {
			if len(opts) > 0 {
				break
			}
			continue
		}
		lowTr := strings.ToLower(tr)
		if strings.HasPrefix(lowTr, "your answer:") || strings.HasPrefix(lowTr, "your answer：") {
			res.InWriteInMode = true
			break
		}
		if m := orcaCheckboxOptionRe.FindStringSubmatch(ln); len(m) == 5 {
			num, _ := strconv.Atoi(m[2])
			if (len(opts) == 0 && num == 1) || (len(opts) > 0 && num == opts[len(opts)-1].num+1) {
				opts = append(opts, parsedOpt{
					num:     num,
					text:    strings.TrimSpace(m[4]),
					cursor:  m[1] != "",
					checked: strings.TrimSpace(m[3]) != "",
					isBox:   true,
				})
				res.MultiSelect = true
				continue
			}
		}
		if m := orcaNumberedOptionRe.FindStringSubmatch(ln); len(m) == 4 {
			num, _ := strconv.Atoi(m[2])
			// Ensure sequential option numbering (1, 2, 3...) so prose lists aren't misread
			if (len(opts) == 0 && num == 1) || (len(opts) > 0 && num == opts[len(opts)-1].num+1) {
				opts = append(opts, parsedOpt{
					num:    num,
					text:   strings.TrimSpace(m[3]),
					cursor: m[1] != "",
				})
				continue
			}
		}
		// Wrapped continuation lines belonging to the question text BEFORE option 1
		if qIdx >= 0 && len(opts) == 0 && len(qExtraLines) < 6 && !strings.HasPrefix(tr, "● ") && !strings.HasPrefix(tr, "○ ") && !strings.HasPrefix(tr, "▸ ") {
			qExtraLines = append(qExtraLines, tr)
			continue
		}
		// Indented continuation line of the previous wrapped option
		if len(opts) > 0 && (strings.HasPrefix(ln, "    ") || strings.HasPrefix(ln, "\t")) && !strings.HasPrefix(tr, "?") && !strings.HasPrefix(tr, "●") && !strings.HasPrefix(tr, "○") {
			opts[len(opts)-1].text += " " + tr
		}
	}
	if len(qExtraLines) > 0 && qText != "" {
		qText = qText + "\n" + strings.Join(qExtraLines, "\n")
	}

	// Capture pre-question AI prose from the terminal viewport (between the last user prompt and qIdx)
	// so even without a transcript file, the user still sees the full AI explanation above the question!
	ctxEnd := qIdx
	if ctxEnd < 0 {
		ctxEnd = optStart
	}
	if ctxEnd > 0 {
		ctxStart := 0
		for i := ctxEnd - 1; i >= 0; i-- {
			tr := strings.TrimSpace(cleaned[i])
			if strings.HasPrefix(tr, "> ") || strings.HasPrefix(tr, "❯ ") {
				ctxStart = i + 1
				break
			}
		}
		var preLines []string
		for i := ctxStart; i < ctxEnd; i++ {
			ln := cleaned[i]
			tr := strings.TrimSpace(ln)
			if tr == "" {
				if len(preLines) > 0 && preLines[len(preLines)-1] != "" {
					preLines = append(preLines, "")
				}
				continue
			}
			if orcaFooterNoiseRe.MatchString(tr) || isOrcaTransientStreamingLine(tr) || isOrcaLiveStepsHeaderLine(tr) {
				continue
			}
			if orcaDividerLineRe.MatchString(tr) && !strings.Contains(tr, "|") {
				continue
			}
			preLines = append(preLines, ln)
		}
		for len(preLines) > 0 && preLines[len(preLines)-1] == "" {
			preLines = preLines[:len(preLines)-1]
		}
		if res.IsApproval && len(preLines) > 0 {
			for i := len(preLines) - 1; i >= max(0, len(preLines)-8); i-- {
				tr := strings.TrimSpace(preLines[i])
				if strings.HasPrefix(tr, "Bash(") || strings.HasPrefix(tr, "Run ") || strings.HasPrefix(tr, "$ ") || strings.HasPrefix(tr, "PS ") || strings.HasPrefix(preLines[i], "  ") {
					res.Command = truncateLine(tr, 400)
					break
				}
			}
		}
		if len(preLines) > 0 {
			preText := strings.TrimSpace(strings.Join(preLines, "\n"))
			if len([]rune(preText)) > len([]rune(res.Context)) {
				res.Context = truncateMarkdown(preText, 12000)
			}
		}
	}

	// Only accept numbered lines as an interactive TUI menu when backed by strong TUI chrome
	// (active nav footer / Write-in input / explicit `Question X/Y:` with cursor or checkbox / cursor-highlighted menu with header or checkbox).
	hasCursor := false
	hasBox := false
	for _, op := range opts {
		if op.cursor {
			hasCursor = true
		}
		if op.isBox {
			hasBox = true
		}
	}
	hasInteractiveEvidence := hasNavFooter || res.InWriteInMode ||
		(qRatio != "" && (hasCursor || hasBox)) ||
		(hasCursor && len(opts) >= 2 && (qIdx >= 0 || hasBox))
	if len(opts) > 0 && hasInteractiveEvidence {
		res.HasInteractiveMenu = true
		for _, op := range opts {
			if op.cursor {
				res.CursorIndex = op.num
			}
			if op.checked {
				res.Checked[op.num] = true
			}
			if orcaWriteInOptionRe.MatchString(op.text) {
				res.WriteInIndex = op.num
				continue
			}
			res.Options = append(res.Options, op.text)
			res.OptionNums = append(res.OptionNums, op.num)
		}
	}

	if qText != "" {
		if qRatio != "" {
			res.Title = fmt.Sprintf("Orca 提问（Question %s）", qRatio)
			res.Prompt = fmt.Sprintf("**Question %s**：%s", qRatio, qText)
		} else if res.IsApproval {
			res.Title = "Orca 会话等待你确认授权"
			res.Prompt = qText
		} else {
			res.Title = "Orca 会话等待你确认"
			res.Prompt = qText
		}
	} else if res.Context != "" {
		res.Prompt = truncateMarkdown(res.Context, 2000)
	}
	return res
}

// =========================================================================
// 4. T3 Code Runner (Official `t3` CLI Thread Engine -> Visible in T3 Code Desktop)
// =========================================================================
type T3CodeRunner struct{}

func (t *T3CodeRunner) StationID() domain.StationID { return domain.StationT3Code }

func findT3DesktopAppExe(t3CLIPath string) string {
	// 1. Parse t3.cmd / t3.bat launcher on Windows to discover the exact bundled Electron binary (e.g. T3 Code (Nightly).exe)
	if runtime.GOOS == "windows" && strings.HasSuffix(strings.ToLower(t3CLIPath), ".cmd") {
		if raw, err := os.ReadFile(t3CLIPath); err == nil {
			for _, ln := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
				if idx := strings.Index(strings.ToLower(ln), ".exe"); idx > 0 {
					// Extract quoted path ending in .exe
					if q1 := strings.LastIndex(ln[:idx], `"`); q1 >= 0 {
						if q2 := strings.Index(ln[idx:], `"`); q2 >= 0 {
							cand := strings.TrimSpace(ln[q1+1 : idx+q2])
							if sysutil.IsExecutableFile(cand) {
								return cand
							}
						}
					}
				}
			}
		}
	}
	if runtime.GOOS == "windows" {
		localApp := os.Getenv("LOCALAPPDATA")
		if localApp != "" {
			globs := []string{
				filepath.Join(localApp, "Programs", "t3code", "T3 Code*.exe"),
				filepath.Join(localApp, "Programs", "T3 Code", "T3 Code*.exe"),
				filepath.Join(localApp, "t3-code", "T3 Code*.exe"),
			}
			for _, g := range globs {
				if matches, err := filepath.Glob(g); err == nil {
					for _, m := range matches {
						if sysutil.IsExecutableFile(m) {
							return m
						}
					}
				}
			}
		}
	}
	return ""
}

func wakeT3DesktopApp(ctx context.Context, t3CLIPath string) {
	if appExe := findT3DesktopAppExe(t3CLIPath); appExe != "" {
		cmd := exec.Command(appExe)
		// Strip ELECTRON_RUN_AS_NODE so the Electron desktop shell boots normally with its local RPC server
		var cleanEnv []string
		for _, kv := range os.Environ() {
			if strings.HasPrefix(strings.ToUpper(kv), "ELECTRON_RUN_AS_NODE=") || strings.HasPrefix(strings.ToUpper(kv), "T3CODE_DESKTOP_CLI_LAUNCHER=") {
				continue
			}
			cleanEnv = append(cleanEnv, kv)
		}
		cmd.Env = cleanEnv
		cmd.Dir = filepath.Dir(appExe)
		_ = cmd.Start()
		return
	}
	wCtx, wCancel := context.WithTimeout(ctx, 8*time.Second)
	_, _, _ = runCmdSplitOutputVisibleDesktop(wCtx, "", "", t3CLIPath, "app")
	wCancel()
}

func resolveT3CLIPath(hint string) string {
	trimmed := strings.TrimSpace(hint)
	lowBase := strings.ToLower(filepath.Base(trimmed))
	if lowBase == "t3" || (runtime.GOOS == "windows" && (lowBase == "t3.cmd" || lowBase == "t3.exe")) {
		if sysutil.IsExecutableFile(trimmed) {
			return trimmed
		}
	}
	lookCands := []string{"t3"}
	if runtime.GOOS == "windows" {
		lookCands = []string{"t3.cmd", "t3.exe", "t3"}
	}
	for _, cand := range lookCands {
		if p, err := exec.LookPath(cand); err == nil {
			return p
		}
	}
	var absCands []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if runtime.GOOS == "windows" {
			absCands = append(absCands,
				filepath.Join(home, ".t3", "bin", "t3.cmd"),
				filepath.Join(home, ".t3", "bin", "t3.exe"),
			)
		} else {
			absCands = append(absCands,
				filepath.Join(home, ".t3", "bin", "t3"),
				filepath.Join(home, ".local", "bin", "t3"),
			)
		}
	}
	if runtime.GOOS != "windows" {
		absCands = append(absCands, "/opt/homebrew/bin/t3", "/usr/local/bin/t3")
	}
	for _, p := range absCands {
		if sysutil.IsExecutableFile(p) {
			return p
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
			pollNow:   make(chan struct{}, 1),
		}
		go sess.run()
		return sess, nil
	}
	// Fallback when official `t3` CLI is unavailable on host
	fallbackPrompt := spec.Prompt
	if spec.ResumeSessionID != "" && strings.TrimSpace(spec.ResumePrompt) != "" {
		fallbackPrompt = spec.ResumePrompt
	}
	var claudeCands []string
	if runtime.GOOS == "windows" {
		claudeCands = append(claudeCands, "claude.exe")
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			claudeCands = append(claudeCands, filepath.Join(home, ".local", "bin", "claude.exe"))
		}
		if appData := os.Getenv("APPDATA"); appData != "" {
			claudeCands = append(claudeCands, filepath.Join(appData, "npm", "node_modules", "@anthropic-ai", "claude-code", "bin", "claude.exe"))
		}
		claudeCands = append(claudeCands, "claude", "claude.cmd")
	} else {
		claudeCands = append(claudeCands, "claude")
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			claudeCands = append(claudeCands, filepath.Join(home, ".local", "bin", "claude"))
		}
		claudeCands = append(claudeCands, "/opt/homebrew/bin/claude", "/usr/local/bin/claude")
	}
	for _, cand := range claudeCands {
		var claudePath string
		if filepath.IsAbs(cand) {
			if sysutil.IsExecutableFile(cand) {
				claudePath = cand
			}
		} else if p, err := exec.LookPath(cand); err == nil {
			claudePath = p
		}
		if claudePath != "" {
			sub := spec
			sub.ExecutablePath = claudePath
			sess := &streamSession{
				spec:       sub,
				emit:       emit,
				detachable: true,
				running:    true,
				sessionID:  spec.ResumeSessionID,
				buildArgs:  buildClaudeArgs,
			}
			go sess.runTurn(context.Background(), fallbackPrompt, spec.ResumeSessionID)
			return sess, nil
		}
	}
	agyCands := []string{"agy"}
	if runtime.GOOS == "windows" {
		agyCands = []string{"agy.exe", "agy"}
	}
	for _, cand := range agyCands {
		if agyPath, err := exec.LookPath(cand); err == nil {
			sub := spec
			sub.ExecutablePath = agyPath
			sess := &streamSession{
				spec:        sub,
				emit:        emit,
				detachable:  true,
				running:     true,
				sessionID:   spec.ResumeSessionID,
				buildArgs:   buildAgyArgs,
				formatStdin: FormatAgyStreamInput,
			}
			go sess.runTurn(context.Background(), fallbackPrompt, spec.ResumeSessionID)
			return sess, nil
		}
	}
	if runtime.GOOS == "windows" {
		return nil, errors.New("T3 Code 线程执行需要本机 t3 CLI（~/.t3/bin/t3.cmd）或 Claude/Antigravity CLI")
	}
	return nil, errors.New("T3 Code 线程执行需要本机 t3 CLI（~/.t3/bin/t3）或 Claude/Antigravity CLI")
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
	steerPending         bool
	sendInFlight         int
	steerGraceUntil      time.Time
	steerBaseRunCount    int
	steerBaselineID      string
	lastObservedRunCount int
	lastObservedRunID    string
	pollNow              chan struct{}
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
	s.mu.Lock()
	s.sendInFlight++
	s.mu.Unlock()
	out, errOut, err := runCmdSplitOutput(ctx, "", text, exePath, "thread", "send", "--json", tid, "-")
	if err != nil {
		s.mu.Lock()
		if s.sendInFlight > 0 {
			s.sendInFlight--
		}
		s.mu.Unlock()
		return fmt.Errorf("发送给 T3 Code 线程失败: %s (%v)", truncateLine(formatCmdErrDetail(out, errOut), 180), err)
	}
	// Atomically arm steerPending AFTER send succeeds using the PRE-SEND run baseline
	// (never overwrite obsCount/obsRunID with lastObserved*, which may already reflect the newly created run!).
	s.mu.Lock()
	if s.sendInFlight > 0 {
		s.sendInFlight--
	}
	s.steerPending = true
	s.steerBaseRunCount = obsCount
	s.steerBaselineID = obsRunID
	s.steerGraceUntil = time.Now().Add(18 * time.Second)
	pollCh := s.pollNow
	s.mu.Unlock()
	if pollCh != nil {
		select {
		case pollCh <- struct{}{}:
		default:
		}
	}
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
	provider := strings.TrimSpace(spec.SubAgent)
	if provider != "" && !hasFlag("--provider") {
		args = append(args, "--provider", provider)
	}
	model := strings.TrimSpace(spec.Model)
	if model == "" && provider != "" && !hasFlag("--model") {
		model = strings.TrimSpace(spec.SubAgentDefaultModel)
	}
	hasProvider := provider != "" || hasFlag("--provider")
	if model != "" && !hasFlag("--model") {
		args = append(args, "--model", model)
		if ef := strings.TrimSpace(spec.Effort); ef != "" && hasProvider && !hasFlag("--option") {
			optKey := "effort"
			if strings.Contains(strings.ToLower(provider), "codex") {
				optKey = "reasoningEffort"
			}
			args = append(args, "--option", optKey+"="+ef)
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

func (s *t3Session) isSendInFlight() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sendInFlight > 0
}

func (s *t3Session) inSteerGrace() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sendInFlight > 0 || (!s.steerGraceUntil.IsZero() && time.Now().Before(s.steerGraceUntil))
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
		emitStep("SYSTEM", "已重连 T3 Code 桌面端线程："+existingTID)
		baseSnap, snapErr := s.snapshotThreadState(s.ctx, existingTID)
		if snapErr != nil && !s.isStopped() {
			lowSnap := strings.ToLower(snapErr.Error())
			if strings.Contains(lowSnap, "refused") || strings.Contains(lowSnap, "connect") || strings.Contains(lowSnap, "timeout") || strings.Contains(lowSnap, "unavailable") {
				wCtx, wCancel := context.WithTimeout(s.ctx, 8*time.Second)
				_, _, _ = runCmdSplitOutputVisibleDesktop(wCtx, "", "", s.spec.ExecutablePath, "app")
				wCancel()
				t := time.NewTimer(1500 * time.Millisecond)
				select {
				case <-s.ctx.Done():
					t.Stop()
					return
				case <-t.C:
				}
			}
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
		outBytes, errBytes, err := sysutil.RunHiddenProcess(lCtx, curSpec.ExecutablePath, args, curSpec.WorkDir, nil, curSpec.Prompt)
		if len(outBytes) > 512*1024 {
			outBytes = outBytes[:512*1024]
		}
		if len(errBytes) > 128*1024 {
			errBytes = errBytes[:128*1024]
		}
		if s.isStopped() {
			return nil, nil, errors.New("aborted")
		}
		return outBytes, errBytes, err
	}

	if prov := strings.TrimSpace(spec.SubAgent); prov != "" {
		effModel := strings.TrimSpace(spec.Model)
		if effModel == "" {
			effModel = strings.TrimSpace(spec.SubAgentDefaultModel)
		}
		desc := "T3 Code · 启动内部智能体 " + prov
		if effModel != "" {
			desc += "（模型：" + effModel
			if ef := strings.TrimSpace(spec.Effort); ef != "" {
				desc += " · 推理：" + ef
			}
			desc += "）"
		}
		emitStep("TOOL", desc)
	}

	outBytes, errBytes, err := launchThread(spec)
	if err != nil && !s.isStopped() {
		lowConn := strings.ToLower(formatCmdErrDetail(outBytes, errBytes))
		if strings.Contains(lowConn, "no running t3 code server") || strings.Contains(lowConn, "not running") || strings.Contains(lowConn, "econnrefused") || strings.Contains(lowConn, "connect") {
			emitStep("TOOL", "T3 Code · 检测到桌面端未启动，正在自动唤起并等待服务就绪…")
			wakeT3DesktopApp(s.ctx, spec.ExecutablePath)
			for _, waitDur := range []time.Duration{3 * time.Second, 3 * time.Second, 4 * time.Second, 4 * time.Second} {
				if s.isStopped() {
					return
				}
				t := time.NewTimer(waitDur)
				select {
				case <-s.ctx.Done():
					t.Stop()
					return
				case <-t.C:
				}
				outBytes, errBytes, err = launchThread(spec)
				if err == nil {
					break
				}
				lowRetry := strings.ToLower(formatCmdErrDetail(outBytes, errBytes))
				if !strings.Contains(lowRetry, "no running t3 code server") && !strings.Contains(lowRetry, "not running") && !strings.Contains(lowRetry, "econnrefused") {
					break
				}
			}
		}
	}
	if err != nil && !s.isStopped() && (strings.TrimSpace(spec.Model) != "" || strings.TrimSpace(spec.SubAgent) != "") {
		low := strings.ToLower(formatCmdErrDetail(outBytes, errBytes))
		if strings.Contains(low, "model") || strings.Contains(low, "provider") || strings.Contains(low, "unknown") {
			if strings.TrimSpace(spec.SubAgent) != "" && strings.TrimSpace(spec.Model) != "" && strings.TrimSpace(spec.SubAgentDefaultModel) != "" && strings.TrimSpace(spec.Model) != strings.TrimSpace(spec.SubAgentDefaultModel) {
				emitStep("SYSTEM", fmt.Sprintf("T3 Code 智能体 %q 不识别模型 %q，已尝试使用其默认模型 %q 启动", spec.SubAgent, spec.Model, spec.SubAgentDefaultModel))
				retrySpec := spec
				retrySpec.Model = spec.SubAgentDefaultModel
				retrySpec.Effort = ""
				outBytes, errBytes, err = launchThread(retrySpec)
			}
			if err != nil && !s.isStopped() {
				emitStep("SYSTEM", fmt.Sprintf("T3 Code 不识别所选智能体/模型（%s / %s），已自动回退使用项目默认配置启动", spec.SubAgent, spec.Model))
				fallbackSpec := spec
				fallbackSpec.SubAgent = ""
				fallbackSpec.SubAgentDefaultModel = ""
				fallbackSpec.Model = ""
				fallbackSpec.Effort = ""
				outBytes, errBytes, err = launchThread(fallbackSpec)
			}
		}
	}

	if s.isStopped() {
		return
	}
	if err != nil {
		msg := formatCmdErrDetail(outBytes, errBytes)
		// Strip noisy Chromium/Electron C++ node_util stderr lines so error messages stay clean and actionable
		var cleanParts []string
		for _, ln := range strings.Split(strings.ReplaceAll(msg, "\r\n", "\n"), "\n") {
			tl := strings.TrimSpace(ln)
			if tl == "" || strings.Contains(tl, "ERROR:electron\\") || strings.Contains(tl, "CompileAndCall failed") {
				continue
			}
			cleanParts = append(cleanParts, tl)
		}
		if len(cleanParts) > 0 {
			msg = strings.Join(cleanParts, " ")
		}
		lowMsg := strings.ToLower(msg)
		if strings.Contains(lowMsg, "no running t3 code server") || strings.Contains(lowMsg, "connect") || strings.Contains(lowMsg, "not running") || strings.Contains(lowMsg, "econnrefused") {
			s.emit(AgentEvent{Kind: EventFailed, Error: fmt.Sprintf("未连接到 T3 Code 桌面端服务（请先打开 T3 Code 客户端后重试）：%s", truncateLine(msg, 160))})
			return
		}
		s.emit(AgentEvent{Kind: EventFailed, Error: fmt.Sprintf("T3 Code 创建线程失败: %s (%v)", truncateLine(msg, 200), err)})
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
	emitStep("SYSTEM", fmt.Sprintf("T3 Code 桌面端已创建可见线程（项目：%s · 线程：%s），可随时切到 T3 Code 继续对话", displayProj, tid))
	if strings.TrimSpace(spec.Prompt) != "" {
		emitStep("USER", truncateMarkdown(strings.TrimSpace(spec.Prompt), 4000))
	}
	s.watchThread(tid, t3ThreadSnapshot{}, false, emitStep)
}

func (s *t3Session) watchThread(threadID string, baseline t3ThreadSnapshot, reattachNoPrompt bool, emitStep func(string, string)) {
	var lastMsgText string
	var lastEmittedMsgText string
	var lastPendingRun string
	consecErrs := 0
	sawNewRun := false
	idleTicks := 0
	nonPendingTicks := 0
	ticker := time.NewTicker(1800 * time.Millisecond)
	defer ticker.Stop()
	firstTick := true

	for {
		if firstTick {
			firstTick = false
		} else {
			select {
			case <-s.ctx.Done():
				return
			case <-s.pollNow:
			case <-ticker.C:
			}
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
		ctx, cancel := context.WithTimeout(s.ctx, 12*time.Second)
		raw, errOut, err := runCmdSplitOutput(ctx, "", "", s.spec.ExecutablePath, "thread", "show", threadID, "--messages", "6", "--json")
		cancel()

		if s.isStopped() {
			return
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
		parsedT3 := len(bytes.TrimSpace(raw)) > 0 && json.Unmarshal(raw, &resp) == nil && (resp.Thread.Status != "" || resp.Thread.RunCount > 0 || len(resp.Messages) > 0)
		if !parsedT3 {
			consecErrs++
			if consecErrs == 4 {
				emitStep("SYSTEM", "T3 Code 线程状态读取暂时超时，桌面端任务仍在运行，星舵正在自动重连…")
			}
			if consecErrs >= 30 {
				detail := formatCmdErrDetail(raw, errOut)
				if detail == "" && err != nil {
					detail = err.Error()
				}
				lowDetail := strings.ToLower(detail)
				if strings.Contains(lowDetail, "not found") || strings.Contains(lowDetail, "no such thread") || strings.Contains(lowDetail, "deleted") {
					s.emit(AgentEvent{Kind: EventFailed, Error: "T3 Code 原线程不存在或已被删除：" + truncateLine(detail, 180)})
				} else {
					s.emit(AgentEvent{Kind: EventFailed, Error: "T3 Code 线程状态暂时无法读取，后台将继续自动尝试恢复连接：" + truncateLine(detail, 180)})
				}
				return
			}
			continue
		}
		consecErrs = 0

		s.mu.Lock()
		s.lastObservedRunCount = resp.Thread.RunCount
		s.lastObservedRunID = resp.Thread.LatestRunID
		s.mu.Unlock()

		st := strings.ToLower(strings.TrimSpace(resp.Thread.Status))
		if resp.Thread.ActiveRunID != "" ||
			resp.Thread.RunCount > baseline.RunCount ||
			(resp.Thread.LatestRunID != "" && resp.Thread.LatestRunID != baseline.LatestRunID) {
			sawNewRun = true
		}
		if resp.Thread.ActiveRunID != "" || st == "running" || st == "working" {
			s.emit(AgentEvent{Kind: EventHeartbeat})
		}

		latestAssistant := ""
		for i := len(resp.Messages) - 1; i >= 0; i-- {
			m := resp.Messages[i]
			if !reattachNoPrompt && baseline.LatestRunID != "" && m.RunID == baseline.LatestRunID {
				// Stop scanning once we hit the pre-send baseline run so Turn N-2 replies can NEVER leak as Turn N!
				break
			}
			if !strings.EqualFold(m.Role, "assistant") || strings.TrimSpace(m.Text) == "" {
				continue
			}
			if !reattachNoPrompt && resp.Thread.LatestRunID != "" && resp.Thread.LatestRunID != baseline.LatestRunID && m.RunID != "" && m.RunID != resp.Thread.LatestRunID {
				continue
			}
			latestAssistant = strings.TrimSpace(m.Text)
			break
		}
		isTurnStreaming := resp.Thread.ActiveRunID != "" || st == "running" || st == "working"
		if latestAssistant != "" && latestAssistant != lastMsgText {
			lastMsgText = latestAssistant
			if !isTurnStreaming || resp.Thread.PendingRequestCount > 0 {
				lastEmittedMsgText = latestAssistant
				emitStep("OUT", truncateMarkdown(latestAssistant, 16000))
			}
		} else if latestAssistant != "" && (!isTurnStreaming || resp.Thread.PendingRequestCount > 0) && latestAssistant != lastEmittedMsgText {
			lastEmittedMsgText = latestAssistant
			emitStep("OUT", truncateMarkdown(latestAssistant, 16000))
		}

		if resp.Thread.PendingRequestCount > 0 {
			sawNewRun = true
			idleTicks = 0
			nonPendingTicks = 0
			key := resp.Thread.LatestRunID
			if key == "" {
				key = "pending"
			}
			if key != lastPendingRun {
				lastPendingRun = key
				cpPrompt := "T3 Code 桌面端线程正在等待你的确认或补充信息；可直接在下方输入回复，或直接在 T3 Code 中操作（星舵会自动同步）。"
				cpContext := truncateMarkdown(latestAssistant, 12000)
				if latestAssistant != "" {
					cpPrompt = truncateMarkdown(latestAssistant, 600)
				}
				s.emit(AgentEvent{
					Kind: EventCheckpoint,
					Checkpoint: &domain.Checkpoint{
						ID:        "cp_" + uuid.NewString()[:8],
						TaskID:    s.spec.TaskID,
						RunID:     s.spec.RunID,
						Kind:      "question",
						Title:     "T3 Code 线程等待你回复",
						Prompt:    cpPrompt,
						Context:   cpContext,
						CreatedAt: time.Now().UTC(),
					},
				})
			}
			continue
		}
		if lastPendingRun != "" {
			nonPendingTicks++
			if nonPendingTicks >= 2 || resp.Thread.ActiveRunID != "" || st == "running" || st == "working" {
				lastPendingRun = ""
				nonPendingTicks = 0
				s.emit(AgentEvent{Kind: EventCheckpointCleared})
			}
		}

		if (sawNewRun || (reattachNoPrompt && resp.Thread.RunCount > 0)) && !s.inSteerGrace() && (st == "failed" || st == "error" || st == "cancelled" || st == "canceled" || st == "aborted") {
			if lastPendingRun != "" {
				lastPendingRun = ""
				s.emit(AgentEvent{Kind: EventCheckpointCleared})
			}
			errSummary := truncateLine(latestAssistant, 220)
			if errSummary == "" {
				errSummary = "T3 Code 线程执行未完成（status=" + resp.Thread.Status + "）"
			}
			s.emit(AgentEvent{Kind: EventFailed, Error: errSummary})
			return
		}
		completedReady := (sawNewRun || (reattachNoPrompt && resp.Thread.RunCount > 0)) && resp.Thread.ActiveRunID == "" && (st == "completed" || st == "done" || st == "idle")
		if completedReady {
			hasNewReply := sawNewRun && latestAssistant != ""
			if s.isSendInFlight() || (s.inSteerGrace() && !hasNewReply) {
				idleTicks = 0
				continue
			}
			idleTicks++
			if (latestAssistant != "" && !reattachNoPrompt) || idleTicks >= 2 {
				if lastPendingRun != "" {
					lastPendingRun = ""
					s.emit(AgentEvent{Kind: EventCheckpointCleared})
				}
				sum := truncateMarkdown(latestAssistant, 16000)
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

// InspectDesktopSession performs a one-shot live read of an Orca or T3 Code desktop session.
func InspectDesktopSession(ctx context.Context, stationID domain.StationID, exePath, sessionID string) (DesktopSessionInfo, error) {
	return InspectDesktopSessionWithRecovery(ctx, stationID, exePath, OrcaRecoveryRequest{SessionID: sessionID})
}

// InspectDesktopSessionWithRecovery performs a live read of an Orca or T3 Code desktop session,
// automatically rebinding rotated Orca terminal handles after reboot and optionally reopening closed conversations.
func InspectDesktopSessionWithRecovery(ctx context.Context, stationID domain.StationID, exePath string, req OrcaRecoveryRequest) (DesktopSessionInfo, error) {
	sid := strings.TrimSpace(req.SessionID)
	if sid == "" && stationID != domain.StationOrca {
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
		} else if lowSt == "failed" || lowSt == "error" || lowSt == "cancelled" || lowSt == "canceled" || lowSt == "aborted" {
			st = "failed"
		}
		return DesktopSessionInfo{
			Found:         true,
			State:         st,
			LatestMessage: latest,
			WorkspacePath: resp.Thread.WorktreePath,
		}, nil

	case domain.StationCodex:
		return InspectCodexLocalSession(sid), nil

	case domain.StationClaude:
		return InspectClaudeLocalSession(sid), nil

	case domain.StationAgy:
		return InspectAgyLocalSession(sid), nil

	case domain.StationOrca:
		exePath = resolveOrcaCLIPath(exePath)
		info := orcaLaunchInfo{}
		var rec DesktopSessionInfo
		if strings.HasPrefix(sid, "orca_session_id:") {
			info.OrcaSessionID = strings.TrimPrefix(sid, "orca_session_id:")
			rec = DesktopSessionInfo{Found: true, SessionID: sid, OrcaSessionID: info.OrcaSessionID}
		} else {
			rec = ResolveOrRecoverOrcaSession(ctx, exePath, req)
			if !rec.Found {
				return DesktopSessionInfo{
					Found:         false,
					State:         "done",
					OrcaResumeCmd: rec.OrcaResumeCmd,
				}, nil
			}
			info.TerminalHandle = rec.SessionID
			info.PaneKey = rec.OrcaPaneKey
			info.WorktreeID = rec.OrcaWorktreeID
			info.OrcaSessionID = rec.OrcaSessionID
		}
		// Stage-2 reopened terminal boots idle at prompt: skip the slow 12s full-screen + 4s agent-list queries
		// so the new handle is persisted to SQLite well before caller timeouts, and NEVER scrape raw terminal tail into LatestMessage!
		if rec.Reopened {
			var quickScreen string
			if info.TerminalHandle != "" {
				qCtx, qCancel := context.WithTimeout(context.Background(), 3*time.Second)
				scr, _, _, qErr := ReadOrcaTerminalScreen(qCtx, exePath, info.TerminalHandle)
				qCancel()
				if qErr == nil && scr != "" {
					quickScreen = scr
				}
			}
			return DesktopSessionInfo{
				Found:          true,
				State:          "done",
				LiveScreen:     quickScreen,
				SessionID:      rec.SessionID,
				OrcaPaneKey:    rec.OrcaPaneKey,
				OrcaSessionID:  rec.OrcaSessionID,
				OrcaWorktreeID: rec.OrcaWorktreeID,
				OrcaResumeCmd:  rec.OrcaResumeCmd,
				Rebound:        true,
				Reopened:       true,
			}, nil
		}
		// Helper: when an existing Orca tab's CLI has exited (either terminal status == "exited" or tail shows
		// `Resume with -c ... agy --conversation=...`), close the dead tab and automatically reopen the session!
		tryReopenExitedTab := func(oldHandle, detectedExitCmd string) (DesktopSessionInfo, bool) {
			resumeCmd := normalizeOrcaResumeCommand(detectedExitCmd)
			if resumeCmd == "" {
				resumeCmd = normalizeOrcaResumeCommand(rec.OrcaResumeCmd)
			}
			if resumeCmd == "" {
				resumeCmd = normalizeOrcaResumeCommand(req.OrcaResumeCmd)
			}
			if !req.AllowReopen || oldHandle == "" {
				return DesktopSessionInfo{OrcaResumeCmd: resumeCmd}, false
			}
			cCtx, cCancel := context.WithTimeout(context.Background(), 4*time.Second)
			_, _, _ = runCmdSplitOutput(cCtx, "", "", exePath, "terminal", "close", "--terminal", oldHandle, "--tab", "--json")
			cCancel()
			invalidateOrcaListCaches()
			reReq := req
			reReq.SessionID = ""
			reReq.OrcaResumeCmd = resumeCmd
			reReq.AllowReopen = true
			reReq.BypassCache = true
			excl := map[string]bool{oldHandle: true}
			for k, v := range req.ExcludeHandles {
				if v {
					excl[k] = true
				}
			}
			reReq.ExcludeHandles = excl
			reRec := ResolveOrRecoverOrcaSession(ctx, exePath, reReq)
			if !reRec.Found || reRec.SessionID == "" || reRec.SessionID == oldHandle {
				return DesktopSessionInfo{OrcaResumeCmd: reRec.OrcaResumeCmd}, false
			}
			var quickScreen string
			qCtx, qCancel := context.WithTimeout(context.Background(), 3*time.Second)
			qScr, _, qSt, _, qErr := ReadOrcaTerminalScreenWithExit(qCtx, exePath, reRec.SessionID)
			qCancel()
			if qErr == nil && qScr != "" && !strings.EqualFold(qSt, "exited") {
				quickScreen = qScr
			}
			return DesktopSessionInfo{
				Found:          true,
				State:          "done",
				LiveScreen:     quickScreen,
				SessionID:      reRec.SessionID,
				OrcaPaneKey:    reRec.OrcaPaneKey,
				OrcaSessionID:  reRec.OrcaSessionID,
				OrcaWorktreeID: reRec.OrcaWorktreeID,
				OrcaResumeCmd:  reRec.OrcaResumeCmd,
				Rebound:        true,
				Reopened:       true,
			}, true
		}
		// Fast startup path: reuse the warm 2s agent-list cache (0ms!) and skip slow 4-page ReadOrcaTerminalFullScreen
		// so active/finished Orca tasks align to their exact status (running/needs_me/review) inside the boot splash (<1s)!
		if req.SkipFullScreenIfActive {
			cachedSt := queryOrcaAgentStateCached(ctx, exePath, info, 2*time.Second)
			if cachedSt.Found && (cachedSt.State == "working" || cachedSt.State == "running" || cachedSt.State == "waiting" || cachedSt.State == "needs_input" || cachedSt.State == "approval") {
				normSt := "working"
				if cachedSt.State == "waiting" || cachedSt.State == "needs_input" || cachedSt.State == "approval" {
					normSt = "waiting"
				}
				var quickActiveScreen string
				if req.CheckInterruptedOnActive && info.TerminalHandle != "" {
					qCtx, qCancel := context.WithTimeout(ctx, 2500*time.Millisecond)
					qScr, _, qSt, _, qErr := ReadOrcaTerminalScreenWithExit(qCtx, exePath, info.TerminalHandle)
					qCancel()
					if qErr == nil && qScr != "" && !strings.EqualFold(qSt, "exited") {
						quickActiveScreen = qScr
						if !isOrcaTUIPickerScreen(qScr) && orcaScreenShowsInterruptedIdle(strings.Split(qScr, "\n")) {
							normSt = "interrupted"
						}
					}
				}
				finalOSID := rec.OrcaSessionID
				if finalOSID == "" {
					finalOSID = cachedSt.OrcaSessionID
				}
				return DesktopSessionInfo{
					Found:          true,
					State:          normSt,
					LatestMessage:  cachedSt.LastAssistantMessage,
					LiveScreen:     quickActiveScreen,
					SessionID:      rec.SessionID,
					OrcaPaneKey:    rec.OrcaPaneKey,
					OrcaSessionID:  finalOSID,
					OrcaWorktreeID: rec.OrcaWorktreeID,
					OrcaResumeCmd:  rec.OrcaResumeCmd,
					Rebound:        rec.Rebound,
					Reopened:       rec.Reopened,
				}, nil
			}
			if cachedSt.Found && (cachedSt.State == "idle" || cachedSt.State == "done" || cachedSt.State == "completed" || cachedSt.State == "failed" || cachedSt.State == "error") {
				normSt := "done"
				if cachedSt.State == "failed" || cachedSt.State == "error" {
					normSt = "failed"
				}
				latest := cachedSt.LastAssistantMessage
				var quickScreen string
				var quickTermSt string
				var quickExitCmd string
				if !req.SkipScreenIfIdle && info.TerminalHandle != "" {
					qCtx, qCancel := context.WithTimeout(ctx, 3*time.Second)
					scr, _, qSt, qExitCmd, qErr := ReadOrcaTerminalScreenWithExit(qCtx, exePath, info.TerminalHandle)
					qCancel()
					if qErr == nil {
						quickTermSt = qSt
						quickExitCmd = qExitCmd
						if scr != "" && !strings.EqualFold(qSt, "exited") {
							quickScreen = scr
						}
					}
				}
				if strings.EqualFold(quickTermSt, "exited") {
					if reopenedInfo, ok := tryReopenExitedTab(info.TerminalHandle, quickExitCmd); ok {
						return reopenedInfo, nil
					}
					if quickExitCmd != "" && rec.OrcaResumeCmd == "" {
						rec.OrcaResumeCmd = quickExitCmd
					}
				} else if quickScreen != "" && !isOrcaTUIPickerScreen(quickScreen) && (normSt == "done" || normSt == "unknown") && orcaScreenShowsLiveExecution(strings.Split(quickScreen, "\n")) {
					// Override stale `orca agent list` `"done"` when the live screen unmistakably shows active execution!
					normSt = "working"
				} else if quickScreen != "" && !isOrcaTUIPickerScreen(quickScreen) && (normSt == "working" || normSt == "waiting") && orcaScreenShowsInterruptedIdle(strings.Split(quickScreen, "\n")) {
					// Override stale `orca agent list` `"working"`/`"waiting"` when the CLI already settled on an interrupted idle screen!
					normSt = "interrupted"
				}
				finalOSID := rec.OrcaSessionID
				if finalOSID == "" {
					finalOSID = cachedSt.OrcaSessionID
				}
				return DesktopSessionInfo{
					Found:          true,
					State:          normSt,
					LatestMessage:  latest,
					LiveScreen:     quickScreen,
					SessionID:      rec.SessionID,
					OrcaPaneKey:    rec.OrcaPaneKey,
					OrcaSessionID:  finalOSID,
					OrcaWorktreeID: rec.OrcaWorktreeID,
					OrcaResumeCmd:  rec.OrcaResumeCmd,
					Rebound:        rec.Rebound,
					Reopened:       rec.Reopened,
				}, nil
			}
		}
		var (
			st         orcaAgentStatus
			liveScreen string
			termStatus string
			exitCmd    string
			resolvedPK string
			resolvedWT string
			wg         sync.WaitGroup
		)
		wg.Add(1)
		go func() {
			defer wg.Done()
			localInfo := info
			if localInfo.TerminalHandle != "" && (localInfo.PaneKey == "" || localInfo.WorktreeID == "") {
				pk, wtID := resolveOrcaTerminalMeta(ctx, exePath, localInfo.TerminalHandle)
				if localInfo.PaneKey == "" && pk != "" {
					localInfo.PaneKey = pk
					resolvedPK = pk
				}
				if localInfo.WorktreeID == "" && wtID != "" {
					localInfo.WorktreeID = wtID
					resolvedWT = wtID
				}
			}
			st = queryOrcaAgentStateCached(ctx, exePath, localInfo, 2*time.Second)
		}()
		if info.TerminalHandle != "" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				rCtx, rCancel := context.WithTimeout(ctx, 12*time.Second)
				fullScr, _, stStr, fromTr, fErr := ReadOrcaTerminalFullScreenForTask(rCtx, exePath, info.TerminalHandle, req.TaskID, req.OrcaResumeCmd)
				if fErr == nil && !fromTr && strings.TrimSpace(req.ExternalTranscriptPath) != "" && !strings.EqualFold(stStr, "exited") {
					if ssotScr, ok := ResolveOrcaTranscriptScreenByPath(rCtx, req.TaskID, req.ExternalTranscriptPath, fullScr); ok && ssotScr != "" {
						fullScr = ssotScr
					}
				}
				rCancel()
				if fErr == nil {
					termStatus = stStr
					liveScreen = fullScr
				}
				if strings.EqualFold(termStatus, "exited") && req.OrcaResumeCmd == "" && rec.OrcaResumeCmd == "" {
					eCtx, eCancel := context.WithTimeout(ctx, 3*time.Second)
					_, _, _, detCmd, _ := ReadOrcaTerminalScreenWithExit(eCtx, exePath, info.TerminalHandle)
					eCancel()
					if detCmd != "" {
						exitCmd = detCmd
					}
				}
			}()
		}
		wg.Wait()
		if rec.OrcaPaneKey == "" && resolvedPK != "" {
			rec.OrcaPaneKey = resolvedPK
		}
		if rec.OrcaWorktreeID == "" && resolvedWT != "" {
			rec.OrcaWorktreeID = resolvedWT
		}
		if exitCmd != "" && rec.OrcaResumeCmd == "" {
			rec.OrcaResumeCmd = exitCmd
		}
		if strings.EqualFold(termStatus, "exited") {
			if reopenedInfo, ok := tryReopenExitedTab(info.TerminalHandle, exitCmd); ok {
				return reopenedInfo, nil
			}
			// Never push an exited shell screen back to UI if reopen was skipped/cooling down.
			liveScreen = ""
		}
		// Use ONLY structured agent LastAssistantMessage when ExactMatch (never overwrite real markdown
		// summaries with raw terminal tail lines or another tab's message!).
		var latest string
		if st.ExactMatch {
			latest = st.LastAssistantMessage
		}
		// Never override explicit Orca idle/done into "waiting", never blindly mark an unindexed PTY as "working",
		// and map exited `--keep-open` terminals to "interrupted" unless agent explicitly reported done/completed!
		normSt := "unknown"
		if strings.EqualFold(termStatus, "exited") {
			if st.ExactMatch && (st.State == "done" || st.State == "completed") {
				normSt = "done"
			} else {
				normSt = "interrupted"
			}
		} else if st.ExactMatch {
			switch st.State {
			case "working", "running":
				normSt = "working"
			case "waiting", "needs_input", "approval":
				normSt = "waiting"
			case "done", "idle", "completed":
				normSt = "done"
			case "failed", "error":
				normSt = "failed"
			}
		} else if liveScreen != "" {
			if pq := parseOrcaTerminalQuestion(strings.Split(liveScreen, "\n"), latest); pq.HasInteractiveMenu {
				normSt = "waiting"
			}
		}
		if !strings.EqualFold(termStatus, "exited") && liveScreen != "" && !isOrcaTUIPickerScreen(liveScreen) {
			screenLines := strings.Split(liveScreen, "\n")
			if (normSt == "done" || normSt == "unknown") && orcaScreenShowsLiveExecution(screenLines) {
				// Live terminal screen unmistakably shows active execution (`esc to cancel`, Braille spinner,
				// `Running command...`, `○ Running (...)`, or queued follow-ups): override stale `orca agent list` `"done"`.
				normSt = "working"
			} else if (normSt == "working" || normSt == "waiting") && orcaScreenShowsInterruptedIdle(screenLines) {
				// Live terminal screen unmistakably settled on user-interrupted idle (`Interrupted · What should ...`):
				// override stale `orca agent list` `"working"`/`"waiting"` so desktop sync never ping-pongs the task back to running!
				normSt = "interrupted"
			}
		}
		finalOSID := rec.OrcaSessionID
		if finalOSID == "" && st.ExactMatch && st.OrcaSessionID != "" {
			finalOSID = st.OrcaSessionID
		}
		return DesktopSessionInfo{
			Found:          st.Found || termStatus != "" || latest != "" || liveScreen != "" || rec.Reopened,
			State:          normSt,
			LatestMessage:  latest,
			LiveScreen:     liveScreen,
			SessionID:      rec.SessionID,
			OrcaPaneKey:    rec.OrcaPaneKey,
			OrcaSessionID:  finalOSID,
			OrcaWorktreeID: rec.OrcaWorktreeID,
			OrcaResumeCmd:  rec.OrcaResumeCmd,
			Rebound:        rec.Rebound,
			Reopened:       rec.Reopened,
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
		exePath = resolveOrcaCLIPath(exePath)
		if exePath == "" {
			return errors.New("未找到 Orca CLI 可执行文件")
		}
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
		_, _, err := runCmdSplitOutputVisibleDesktop(opCtx, "", "", exePath, "open")
		opCancel()
		return err
	case domain.StationT3Code:
		t3CLI := resolveT3CLIPath(exePath)
		if t3CLI == "" {
			if runtime.GOOS == "windows" {
				return errors.New("未找到官方 t3 CLI（~/.t3/bin/t3.cmd）")
			}
			return errors.New("未找到官方 t3 CLI（~/.t3/bin/t3）")
		}
		targetDir := strings.TrimSpace(repoPath)
		if targetDir == "" {
			targetDir = strings.TrimSpace(workDir)
		}
		args := []string{"app"}
		if targetDir != "" {
			args = append(args, targetDir)
		}
		// Start without killing the child process group on timeout so cold-starting the desktop GUI app survives.
		cmd := exec.Command(t3CLI, args...)
		sysutil.HideCmdWindow(cmd)
		if err := cmd.Start(); err != nil {
			return err
		}
		go func() { _ = cmd.Wait() }()
		return nil
	case domain.StationCodex:
		opCtx, opCancel := context.WithTimeout(ctx, 8*time.Second)
		defer opCancel()
		return OpenCodexDesktop(opCtx, sessionID)
	case domain.StationCursor:
		opCtx, opCancel := context.WithTimeout(ctx, 8*time.Second)
		defer opCancel()
		return OpenCursorDesktop(opCtx, exePath, repoPath, workDir)
	default:
		return fmt.Errorf("工位 %s 无独立桌面客户端窗口", stationID)
	}
}

// formatOrcaScreen preserves the full rendered native terminal screen from `orca terminal read --screen`
// (trimming leading/trailing blank rows and capping size) so StarHelm renders an authentic live terminal view.
// collapseTerminalCarriageReturns collapses carriage-return (\r) progress-bar overwrites cleanly:
// strips ANSI erase-in-line (\x1b[0?K / \x1b[2K) and keeps the final non-empty rendered frame so
// ANSI colors and shorter final frames ("Downloading 100%\rDone") never slice escapes or leave stale tails.
func collapseTerminalCarriageReturns(ln string) string {
	if !strings.ContainsRune(ln, '\r') {
		return ln
	}
	parts := strings.Split(ln, "\r")
	last := ""
	for segIdx, seg := range parts {
		erasedLine := strings.Contains(seg, "\x1b[2K") || strings.Contains(seg, "\x1b[1K") ||
			(segIdx > 0 && (strings.HasPrefix(seg, "\x1b[K") || strings.HasPrefix(seg, "\x1b[0K")))
		work := seg
		for _, fullErase := range []string{"\x1b[2K", "\x1b[1K"} {
			if idx := strings.LastIndex(work, fullErase); idx >= 0 {
				work = work[idx+len(fullErase):]
			}
		}
		cleaned := work
		for _, code := range []string{"\x1b[2K", "\x1b[1K", "\x1b[0K", "\x1b[K"} {
			cleaned = strings.ReplaceAll(cleaned, code, "")
		}
		if strings.TrimSpace(orcaAnsiRe.ReplaceAllString(cleaned, "")) != "" {
			last = cleaned
		} else if erasedLine {
			last = ""
		}
	}
	return last
}

var (
	orcaFenceLineRe  = regexp.MustCompile("^\\s*(`{3,}|~{3,})([A-Za-z0-9_.+-]*)(?:\\s+[^\\r\\n`~]*)?\\s*$")
	orcaFenceCloseRe = regexp.MustCompile("^[ \\t]*(`{3,}|~{3,})[ \\t]*$")
)

type orcaNestedFence struct {
	ch     byte
	n      int
	indent int
}

type orcaFenceTracker struct {
	open   bool
	ch     byte
	n      int
	indent int
	lang   string
	nested []orcaNestedFence
}

func isOrcaDocFenceLang(lang string) bool {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "markdown", "md", "mdx", "rmd", "text", "txt", "plain", "plaintext":
		return true
	default:
		return false
	}
}

func leadingIndentWidth(s string) int {
	w := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' {
			w++
		} else if s[i] == '\t' {
			w += 4
		} else {
			break
		}
	}
	return w
}

func parseOrcaFenceOpen(plain string) (indent int, ch byte, n int, lang string, ok bool) {
	m := orcaFenceLineRe.FindStringSubmatch(plain)
	if len(m) < 3 {
		return 0, 0, 0, "", false
	}
	return leadingIndentWidth(plain), m[1][0], len(m[1]), strings.TrimSpace(m[2]), true
}

func parseOrcaFenceClose(plain string) (indent int, ch byte, n int, ok bool) {
	m := orcaFenceCloseRe.FindStringSubmatch(plain)
	if len(m) < 2 {
		return 0, 0, 0, false
	}
	return leadingIndentWidth(plain), m[1][0], len(m[1]), true
}

func isOrcaFenceLookaheadStop(raw string) bool {
	plain := orcaAnsiRe.ReplaceAllString(raw, "")
	tr := strings.TrimSpace(plain)
	if tr == "" {
		return false
	}
	if strings.HasPrefix(tr, "❯ ") || strings.HasPrefix(plain, "> 任务：") {
		return true
	}
	if r := []rune(tr); len(r) > 0 && r[0] >= 0xE0B0 && r[0] <= 0xE0B7 {
		return true
	}
	return false
}

// hasOrcaNetFenceClosers checks whether lines[start:] contains at least `need` net matching
// closing fences (accounting for paired inner language-tagged openers like ```json ... ```).
func hasOrcaNetFenceClosers(lines []string, start int, ch byte, minLen int, need int, stopAtBoundary bool) bool {
	if need <= 0 {
		return true
	}
	bal := 0
	for i := start; i < len(lines); i++ {
		if stopAtBoundary && isOrcaFenceLookaheadStop(lines[i]) {
			break
		}
		plain := orcaAnsiRe.ReplaceAllString(lines[i], "")
		if _, cCh, cLen, ok := parseOrcaFenceClose(plain); ok {
			if cCh == ch && cLen >= minLen {
				bal++
				if bal >= need {
					return true
				}
			}
			continue
		}
		if _, oCh, oLen, oLang, ok := parseOrcaFenceOpen(plain); ok && oLang != "" {
			if oCh == ch && oLen >= minLen {
				bal--
			}
		}
	}
	return false
}

func (t *orcaFenceTracker) reset() {
	t.open = false
	t.ch = 0
	t.n = 0
	t.indent = 0
	t.lang = ""
	t.nested = t.nested[:0]
}

// step advances the fence state machine at lines[idx] and reports whether this line toggled
// the outer fence (opened or closed) or stayed inside/outside an outer fence.
func (t *orcaFenceTracker) step(lines []string, idx int, stopAtBoundary bool) (isFenceLine bool) {
	plain := orcaAnsiRe.ReplaceAllString(lines[idx], "")
	if !t.open {
		indent, ch, n, lang, ok := parseOrcaFenceOpen(plain)
		if !ok {
			return false
		}
		t.open = true
		t.ch = ch
		t.n = n
		t.indent = indent
		t.lang = lang
		t.nested = t.nested[:0]
		return true
	}

	if cIndent, cCh, cLen, ok := parseOrcaFenceClose(plain); ok {
		if cCh == t.ch && cLen >= t.n {
			if len(t.nested) > 0 {
				top := t.nested[len(t.nested)-1]
				if cCh == top.ch && cLen >= top.n && hasOrcaNetFenceClosers(lines, idx+1, t.ch, t.n, len(t.nested), stopAtBoundary) {
					t.nested = t.nested[:len(t.nested)-1]
					return false
				}
				t.reset()
				return true
			}
			if cIndent > t.indent && hasOrcaNetFenceClosers(lines, idx+1, t.ch, t.n, 2, stopAtBoundary) {
				t.nested = append(t.nested, orcaNestedFence{ch: cCh, n: cLen, indent: cIndent})
				return false
			}
			t.reset()
			return true
		}
		return false
	}

	if oIndent, oCh, oLen, oLang, ok := parseOrcaFenceOpen(plain); ok && oLang != "" {
		if oCh == t.ch && oLen >= t.n && (isOrcaDocFenceLang(t.lang) || oIndent > t.indent) {
			if hasOrcaNetFenceClosers(lines, idx+1, t.ch, t.n, len(t.nested)+2, stopAtBoundary) {
				t.nested = append(t.nested, orcaNestedFence{ch: oCh, n: oLen, indent: oIndent})
			}
		}
	}
	return false
}

// orcaOpenFenceState tracks Markdown code-fence parity across lines (including nested same-length
// fences inside ```markdown / indented blocks) and reports whether the sequence ends inside an
// unclosed outer fenced block (ch = '`' or '~', n >= 3).
func orcaOpenFenceState(lines []string) (open bool, ch byte, n int) {
	var tr orcaFenceTracker
	for i := range lines {
		tr.step(lines, i, false)
	}
	return tr.open, tr.ch, tr.n
}

// balanceHeadTruncatedFences fixes fence parity after slicing off a leading prefix of lines:
// if the dropped prefix left an open fence, advance past its closing fence (or drop the orphan closer)
// so surviving prose/code parity is never inverted.
func balanceHeadTruncatedFences(dropped, kept []string) []string {
	if len(dropped) == 0 || len(kept) == 0 {
		return kept
	}
	combined := make([]string, 0, len(dropped)+len(kept))
	combined = append(combined, dropped...)
	combined = append(combined, kept...)
	var tr orcaFenceTracker
	for i := 0; i < len(dropped); i++ {
		tr.step(combined, i, false)
	}
	if !tr.open {
		return kept
	}
	ch, n := tr.ch, tr.n
	for i := 0; i < len(kept); i++ {
		tr.step(combined, len(dropped)+i, false)
		if !tr.open {
			if i+1 < len(kept) {
				return kept[i+1:]
			}
			return nil
		}
	}
	// Opened in dropped prefix and never closed in kept: prepend a neutral opener so kept stays valid.
	return append([]string{strings.Repeat(string(ch), n)}, kept...)
}

func formatOrcaScreen(lines []string) string {
	return formatOrcaScreenOpts(lines, true)
}

func formatOrcaTranscriptScreen(lines []string) string {
	return formatOrcaScreenOpts(lines, false)
}

func formatOrcaScreenOpts(lines []string, cleanPreamble bool) string {
	if len(lines) == 0 {
		return ""
	}
	trimmed := make([]string, len(lines))
	for i, ln := range lines {
		trimmed[i] = strings.TrimRight(collapseTerminalCarriageReturns(ln), " \t\r")
	}
	start := 0
	for start < len(trimmed) && strings.TrimSpace(trimmed[start]) == "" {
		start++
	}
	end := len(trimmed)
	for end > start && strings.TrimSpace(trimmed[end-1]) == "" {
		end--
	}
	if start >= end {
		return ""
	}
	// Collapse excessive consecutive blank lines (>1) inside the viewport
	var out []string
	blankRun := 0
	for _, ln := range trimmed[start:end] {
		if strings.TrimSpace(ln) == "" {
			blankRun++
			if blankRun <= 1 {
				out = append(out, "")
			}
			continue
		}
		blankRun = 0
		out = append(out, ln)
	}
	if cleanPreamble {
		out = cleanOrcaStartupPreambleLines(out)
		out = stripOrcaExitedResumeNoticeLines(out)
	}
	res := strings.Join(out, "\n")
	if len(res) > 512*1024 {
		cutByte := len(res) - 512*1024
		nl := strings.IndexByte(res[cutByte:], '\n')
		if nl >= 0 {
			splitPos := cutByte + nl + 1
			droppedLines := strings.Split(res[:splitPos], "\n")
			keptLines := strings.Split(res[splitPos:], "\n")
			keptLines = balanceHeadTruncatedFences(droppedLines, keptLines)
			res = strings.Join(keptLines, "\n")
		} else {
			res = res[cutByte:]
			for len(res) > 0 && (res[0]&0xC0) == 0x80 {
				res = res[1:]
			}
		}
	}
	return res
}

// IsOrcaTUIPickerScreen reports whether a rendered screen is an interactive TUI modal (/resume, /model, /skills).
func IsOrcaTUIPickerScreen(screen string) bool {
	return isOrcaTUIPickerScreen(screen)
}

func isOrcaTransientPickerLine(tr string) bool {
	low := strings.ToLower(strings.TrimSpace(tr))
	if low == "" || len([]rune(low)) > 110 {
		return false
	}
	if strings.HasPrefix(low, "keyboard:") ||
		low == "mcp servers" || low == "configure mcp servers" || low == "manage mcp servers" ||
		strings.Contains(low, "loading conversations") ||
		strings.Contains(low, "no conversations available") ||
		strings.Contains(low, "press enter to return") ||
		strings.Contains(low, "type to search conversations") ||
		strings.Contains(low, "(tab to cycle)") ||
		(strings.Contains(low, "enter select") && (strings.Contains(low, "esc go back") || strings.Contains(low, "tab switch tab") || strings.Contains(low, "tab complete"))) ||
		((strings.Contains(tr, "↑/↓") || strings.Contains(tr, "↑↓") || strings.Contains(tr, "←/→")) && (strings.Contains(low, "enter") || strings.Contains(low, "esc") || strings.Contains(low, "navigate") || strings.Contains(low, "complete") || strings.Contains(low, "toggle"))) ||
		((strings.Contains(low, "enter to select") || strings.Contains(low, "enter to view") || strings.Contains(low, "space to toggle")) && strings.Contains(low, "esc")) ||
		(strings.HasPrefix(low, "[1-") && strings.Contains(low, " of ") && strings.Contains(low, " items]")) {
		return true
	}
	return false
}

func isOrcaTUIPickerScreen(screen string) bool {
	lines := strings.Split(screen, "\n")
	checked := 0
	strongHits := 0
	pickerWeakHits := 0
	cursorHits := 0
	for i := len(lines) - 1; i >= 0 && checked < 24; i-- {
		tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(lines[i], ""))
		if tr == "" {
			continue
		}
		checked++
		low := strings.ToLower(tr)
		// Interactive ask_question / approval checkpoints are NOT slash-command pickers (/mcp, /model, /resume):
		// never let them hijack livePickerScreens, hide the transcript, or suppress checkpoint wakeups!
		if orcaTUIQuestionHeaderRe.MatchString(tr) || strings.Contains(low, "write-in...") ||
			strings.Contains(low, "esc skip") || strings.Contains(low, "enter submit") {
			return false
		}
		if isOrcaTransientPickerLine(tr) {
			if strings.HasPrefix(low, "keyboard:") || strings.Contains(low, "(tab to cycle)") ||
				strings.Contains(low, "loading conversations") || strings.Contains(low, "type to search conversations") ||
				(strings.Contains(low, "enter select") && strings.Contains(low, "esc")) ||
				(strings.HasPrefix(low, "[1-") && strings.Contains(low, " of ") && strings.Contains(low, " items]")) {
				strongHits++
			} else {
				pickerWeakHits++
			}
		} else if len([]rune(tr)) <= 100 && (strings.HasPrefix(tr, "› ") || strings.HasPrefix(tr, "❯ ")) {
			cursorHits++
		}
	}
	return strongHits >= 1 || pickerWeakHits >= 2 || (pickerWeakHits >= 1 && cursorHits >= 1)
}

var orcaLiveStepsHeaderRe = regexp.MustCompile("^[\u2800-\u28ff]\\s*(?:\\d+/\\d+\\s+steps\\b|⏳\\s*•)")

func isOrcaLiveStepsHeaderLine(tr string) bool {
	if tr == "" {
		return false
	}
	if orcaLiveStepsHeaderRe.MatchString(tr) {
		return true
	}
	// Wrapped or partially overwritten braille spinner line (e.g. "⣷  2/6 steps · Work9.1% 剩余 │ ...")
	r, _ := utf8.DecodeRuneInString(tr)
	if r >= '\u2800' && r <= '\u28ff' {
		low := strings.ToLower(tr)
		if strings.Contains(low, "steps") || strings.Contains(low, "working") || strings.Contains(tr, "剩余 │") || strings.Contains(tr, "重置:") {
			return true
		}
	}
	return false
}

var orcaChecklistMoreRe = regexp.MustCompile(`(?i)^(?:⋮|…|\.{3})\s*\d+\s+more\b`)

func isOrcaChecklistMoreLine(tr string) bool {
	return orcaChecklistMoreRe.MatchString(strings.TrimSpace(tr))
}

func isOrcaChecklistItemLine(tr string) bool {
	if tr == "" {
		return false
	}
	if isOrcaChecklistMoreLine(tr) {
		return true
	}
	if strings.HasPrefix(tr, "⎿") || strings.HasPrefix(tr, "└") {
		rest := strings.TrimSpace(strings.TrimLeft(tr, "⎿└ "))
		for _, pfx := range []string{"● ", "○ ", "✓ ", "✔ ", "✗ ", "✕ ", "◐ ", "◑ "} {
			if strings.HasPrefix(rest, pfx) {
				return true
			}
		}
		return false
	}
	for _, pfx := range []string{"○ ", "✓ ", "✔ ", "✗ ", "✕ ", "● "} {
		if strings.HasPrefix(tr, pfx) {
			// Guard against permanent tool-call lines like "● Ran (...)", "● Read (...)", "● Explored ...", "● Called ..."
			if pfx == "● " {
				rest := strings.TrimSpace(tr[len(pfx):])
				for _, perm := range []string{
					"Ran ", "Ran(", "Read ", "Read(", "Edit ", "Edit(", "Write ", "Write(",
					"Called ", "Searched ", "Updated ", "Created ", "Deleted ", "Tool ",
					"Explored ", "Exploring ", "Used ", "Listed ", "Checked ", "Found ",
					"Grepped ", "Viewed ", "Opened ", "Agent(", "Spawned ", "Thinking ", "Running ",
				} {
					if strings.HasPrefix(rest, perm) {
						return false
					}
				}
			}
			return true
		}
	}
	return false
}

// stripOrcaLiveChecklistFooter checks whether lines[:cut] ends with Antigravity/Orca's live animated
// "⣿ 0/6 steps · <thought> / ⎿ ● ... / ○ ..." progress checklist widget and returns the index before it
// so MergeOrcaScreenHistory treats the whole animated widget as transient footer rather than permanent scrollback.
func stripOrcaLiveChecklistFooter(lines []string, cut int) int {
	plainTrim := func(s string) string { return strings.TrimSpace(orcaAnsiRe.ReplaceAllString(s, "")) }
	i := cut
	for i > 0 && plainTrim(lines[i-1]) == "" {
		i--
	}
	if i == 0 {
		return cut
	}
	// Direct single/multi-line live steps spinner with no checklist items beneath it
	if isOrcaLiveStepsHeaderLine(plainTrim(lines[i-1])) {
		return i - 1
	}
	// Walk upward across checklist items (○ / ● / ✓ / ⎿ ...) and up to 10 wrapped thought-preview lines
	// to locate the owning braille-spinner `N/M steps` header.
	sawItem := false
	sawTreeRoot := false
	wrappedThought := 0
	limit := max(0, i-38)
	for j := i - 1; j >= limit; j-- {
		tr := plainTrim(lines[j])
		if tr == "" {
			if sawTreeRoot {
				wrappedThought++
				if wrappedThought > 10 {
					break
				}
				continue
			}
			break
		}
		if isOrcaLiveStepsHeaderLine(tr) {
			if sawItem || wrappedThought <= 10 {
				return j
			}
			return cut
		}
		if !sawTreeRoot && isOrcaChecklistItemLine(tr) {
			sawItem = true
			if strings.HasPrefix(tr, "⎿") || strings.HasPrefix(tr, "└") {
				sawTreeRoot = true
			}
			continue
		}
		// Between the `N/M steps · <long thought...>` header and `⎿ ● ...`, the thought text may wrap 1-10 lines
		// in narrower viewports (e.g. long Antigravity reasoning summary lines).
		if sawItem && wrappedThought < 10 && !strings.HasPrefix(tr, "> ") && !strings.HasPrefix(tr, "● Ran") && !strings.HasPrefix(tr, "● Read") && !strings.HasPrefix(tr, "● Called") && !strings.HasPrefix(tr, "● Explored") && !strings.HasPrefix(tr, "● Edited") && !strings.HasPrefix(tr, "● Calling") {
			wrappedThought++
			continue
		}
		break
	}
	return cut
}

// collapseOrcaLiveChecklistDuplicates removes consecutive stale animated snapshots of the live
// `N/M steps` + `⎿` checklist block (and any identical immediately preceding anchor line like `● Ran (...)`)
// so neither live polling nor raw ConPTY scrollback retains repeated spinner frames.
func collapseOrcaLiveChecklistDuplicates(lines []string) []string {
	plainTrim := func(s string) string { return strings.TrimSpace(orcaAnsiRe.ReplaceAllString(s, "")) }
	type liveBlock struct {
		start int // inclusive: live steps header (or immediately preceding anchor line when duplicated)
		hdr   int // index of isOrcaLiveStepsHeaderLine
		end   int // exclusive
	}
	var blocks []liveBlock
	n := len(lines)
	for i := 0; i < n; i++ {
		tr := plainTrim(lines[i])
		if !isOrcaLiveStepsHeaderLine(tr) {
			continue
		}
		// Scan forward over up to 4 wrapped thought lines + checklist items
		j := i + 1
		wrapped := 0
		sawTree := false
		for j < n && j-i <= 26 {
			tj := plainTrim(lines[j])
			if tj == "" {
				if sawTree {
					break
				}
				wrapped++
				if wrapped > 2 {
					break
				}
				j++
				continue
			}
			if isOrcaChecklistItemLine(tj) {
				if strings.HasPrefix(tj, "⎿") || strings.HasPrefix(tj, "└") {
					sawTree = true
				}
				j++
				continue
			}
			if !sawTree && wrapped < 4 && !isOrcaLiveStepsHeaderLine(tj) && !strings.HasPrefix(tj, "> ") && !strings.HasPrefix(tj, "● Ran") && !strings.HasPrefix(tj, "● Read") && !strings.HasPrefix(tj, "● Called") {
				wrapped++
				j++
				continue
			}
			break
		}
		if sawTree || j > i+1 {
			blocks = append(blocks, liveBlock{start: i, hdr: i, end: j})
			i = j - 1
		}
	}
	if len(blocks) < 2 {
		return lines
	}
	drop := make([]bool, n)
	for b := 0; b < len(blocks)-1; b++ {
		cur := blocks[b]
		nxt := blocks[b+1]
		// Check what sits between cur.end and nxt.hdr: only blank lines or a single repeated anchor line (e.g. "● Ran (...)")
		nonEmptyBetween := 0
		betweenIdx := -1
		for k := cur.end; k < nxt.hdr; k++ {
			if plainTrim(lines[k]) != "" {
				nonEmptyBetween++
				betweenIdx = k
			}
		}
		if nonEmptyBetween == 0 {
			for k := cur.hdr; k < cur.end; k++ {
				drop[k] = true
			}
		} else if nonEmptyBetween == 1 && betweenIdx >= 0 {
			// Look for the nearest non-empty line right before cur.hdr
			prevAnchor := cur.hdr - 1
			for prevAnchor >= 0 && (drop[prevAnchor] || plainTrim(lines[prevAnchor]) == "") {
				prevAnchor--
			}
			if prevAnchor >= 0 && plainTrim(lines[prevAnchor]) == plainTrim(lines[betweenIdx]) {
				// Drop the earlier duplicate checklist block AND the duplicated anchor line before nxt
				for k := cur.hdr; k < cur.end; k++ {
					drop[k] = true
				}
				drop[betweenIdx] = true
			}
		}
	}
	out := make([]string, 0, n)
	for i, ln := range lines {
		if !drop[i] {
			out = append(out, ln)
		}
	}
	return out
}

var orcaSubagentDurationRe = regexp.MustCompile(`·\s*(?:\d+h\s*)?(?:\d+m\s*)?\d+s\s*$`)

// isOrcaLiveSubagentLine detects live Antigravity/Orca subagent status footer lines rendered below
// the prompt box, both bordered (`│ ● Agent(...)`) and borderless (`  ● Agent(research: ...) · Gemini 4 Neon ... · 2m40s`).
func isOrcaLiveSubagentLine(s string) bool {
	tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(s, ""))
	if tr == "" || !strings.Contains(tr, "Agent(") || !strings.Contains(tr, ")") {
		return false
	}
	if strings.HasPrefix(tr, "|") || strings.HasPrefix(tr, "│") || strings.Contains(tr, "| ● Agent(") || strings.Contains(tr, "│ ● Agent(") || strings.Contains(tr, "| ○ Agent(") || strings.Contains(tr, "│ ○ Agent(") {
		return true
	}
	// Strip leading bullet/spinner glyph (`●`, `○`, braille spinner) and check for `Agent(...) · ...`
	rest := strings.TrimSpace(strings.TrimLeftFunc(tr, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '●' || r == '○' || r == '◐' || r == '◑' || r == '◒' || r == '◓' || (r >= 0x2800 && r <= 0x28FF)
	}))
	if !strings.HasPrefix(rest, "Agent(") {
		return false
	}
	return strings.Contains(rest, "· ") || orcaSubagentDurationRe.MatchString(tr)
}

// stripOrcaLiveSubagentFooter peels one or more live `● Agent(...)` subagent footer lines (including
// 1-2 wrapped continuation lines ending with `· 2m42s` in narrower viewports) from the tail of lines[:cut].
func stripOrcaLiveSubagentFooter(lines []string, cut int) int {
	i := cut
	for i > 0 && strings.TrimSpace(orcaAnsiRe.ReplaceAllString(lines[i-1], "")) == "" {
		i--
	}
	if i == 0 {
		return cut
	}
	cur := i
	strippedAny := false
	for cur > 0 {
		tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(lines[cur-1], ""))
		if tr == "" {
			if strippedAny {
				cur--
				continue
			}
			break
		}
		if isOrcaLiveSubagentLine(tr) {
			cur--
			strippedAny = true
			continue
		}
		// Check for a 1-2 line wrapped continuation of an immediately preceding `● Agent(...)` line
		if orcaSubagentDurationRe.MatchString(tr) || strippedAny {
			foundOwner := -1
			for back := 1; back <= 3 && cur-1-back >= 0; back++ {
				cand := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(lines[cur-1-back], ""))
				if cand == "" || isOrcaFullWidthRuleLine(cand) {
					break
				}
				if isOrcaLiveSubagentLine(cand) {
					foundOwner = cur - 1 - back
					break
				}
			}
			if foundOwner >= 0 {
				cur = foundOwner
				strippedAny = true
				continue
			}
		}
		break
	}
	if strippedAny {
		return cur
	}
	return cut
}

// collapseOrcaSubagentFooterDuplicates removes any leaked transient `─── / > / ─── / ● Agent(...)`
// subagent footer chrome blocks that were previously accumulated into scrollback mainLines.
func collapseOrcaSubagentFooterDuplicates(lines []string) []string {
	if len(lines) == 0 {
		return lines
	}
	hasAgent := false
	for _, ln := range lines {
		if strings.Contains(ln, "Agent(") {
			hasAgent = true
			break
		}
	}
	if !hasAgent {
		return lines
	}
	n := len(lines)
	drop := make([]bool, n)
	plainOf := func(s string) string {
		return strings.TrimSpace(orcaAnsiRe.ReplaceAllString(s, ""))
	}
	for i := 0; i < n; i++ {
		if drop[i] || !isOrcaLiveSubagentLine(lines[i]) {
			continue
		}
		// Mark this live subagent line and any 1-2 wrapped continuation lines right below it
		start := i
		end := i + 1
		for end < n && end-i <= 3 {
			tr := plainOf(lines[end])
			if tr == "" || isOrcaFullWidthRuleLine(tr) || isOrcaLiveSubagentLine(tr) || strings.HasPrefix(tr, ">") || strings.HasPrefix(tr, "● ") || strings.HasPrefix(tr, "○ ") {
				break
			}
			// Wrapped continuation line belonging to the subagent summary (typically ends with `· 2m42s`)
			if orcaSubagentDurationRe.MatchString(tr) || (end+1 < n && orcaSubagentDurationRe.MatchString(plainOf(lines[end+1]))) {
				end++
				continue
			}
			break
		}
		for k := start; k < end; k++ {
			drop[k] = true
		}
		// Also strip an immediately preceding empty prompt box (`─── / > / ───`) that belonged exclusively to this leaked footer!
		p := start - 1
		for p >= 0 && (drop[p] || plainOf(lines[p]) == "") {
			p--
		}
		if p >= 0 && isOrcaFullWidthRuleLine(plainOf(lines[p])) {
			ruleBot := p
			q := ruleBot - 1
			for q >= 0 && plainOf(lines[q]) == "" {
				q--
			}
			if q >= 0 && (plainOf(lines[q]) == ">" || plainOf(lines[q]) == "❯") {
				r := q - 1
				for r >= 0 && plainOf(lines[r]) == "" {
					r--
				}
				from := q
				if r >= 0 && isOrcaFullWidthRuleLine(plainOf(lines[r])) {
					from = r
				}
				for k := from; k <= ruleBot; k++ {
					drop[k] = true
				}
			}
		}
		// Also strip a trailing divider rule right after the leaked subagent block if followed by another prompt box/agent block
		t := end
		for t < n && plainOf(lines[t]) == "" {
			t++
		}
		if t < n && isOrcaFullWidthRuleLine(plainOf(lines[t])) {
			drop[t] = true
		}
		i = end - 1
	}
	out := make([]string, 0, n)
	for i, ln := range lines {
		if !drop[i] {
			out = append(out, ln)
		}
	}
	return out
}

// keepLatestOrcaFooterSubagentBlock trims any earlier stacked `─── / > / ─── / ● Agent(...)` copies
// inside a peeled footer slice, keeping only the latest prompt-box + live subagent status + bottom bar.
func keepLatestOrcaFooterSubagentBlock(footer []string) []string {
	if len(footer) == 0 {
		return footer
	}
	plainOf := func(s string) string {
		return strings.TrimSpace(orcaAnsiRe.ReplaceAllString(s, ""))
	}
	// Count distinct `● Agent(...)` groups separated by non-subagent chrome (e.g. `─── / > / ───`)
	lastGroupStart := -1
	groups := 0
	inGroup := false
	for i, ln := range footer {
		if isOrcaLiveSubagentLine(ln) {
			if !inGroup {
				groups++
				lastGroupStart = i
				inGroup = true
			}
		} else if plainOf(ln) != "" && !orcaSubagentDurationRe.MatchString(plainOf(ln)) {
			inGroup = false
		}
	}
	if groups <= 1 || lastGroupStart <= 0 {
		return footer
	}
	// Walk upward from lastGroupStart to include its immediately owning `─── / > / ───` prompt box (if present)
	keepFrom := lastGroupStart
	p := lastGroupStart - 1
	for p >= 0 && plainOf(footer[p]) == "" {
		p--
	}
	if p >= 0 && isOrcaFullWidthRuleLine(plainOf(footer[p])) {
		q := p - 1
		for q >= 0 && plainOf(footer[q]) == "" {
			q--
		}
		if q >= 0 && (plainOf(footer[q]) == ">" || plainOf(footer[q]) == "❯") {
			keepFrom = q
			r := q - 1
			for r >= 0 && plainOf(footer[r]) == "" {
				r--
			}
			if r >= 0 && isOrcaFullWidthRuleLine(plainOf(footer[r])) {
				keepFrom = r
			}
		} else {
			keepFrom = p
		}
	}
	return footer[keepFrom:]
}

// cleanOrcaExpandSuffix removes trailing ConPTY cursor-overwrite garbage after "(ctrl+o to expand)"
// (e.g. "... (ctrl+o to expand)tool..", "... (ctrl+o to expand)Scheduling...", "... (ctrl+o to expand)ling M").
func cleanOrcaExpandSuffix(ln string) string {
	const marker = "(ctrl+o to expand)"
	idx := strings.Index(ln, marker)
	if idx < 0 {
		return ln
	}
	tail := strings.TrimSpace(ln[idx+len(marker):])
	if tail == "" {
		return ln
	}
	return ln[:idx+len(marker)]
}

func normalizeOrcaBlinkingLineKey(ln string) (key string, cleanLine string, ok bool) {
	cleanLine = cleanOrcaExpandSuffix(ln)
	tr := strings.TrimSpace(strings.ReplaceAll(orcaAnsiRe.ReplaceAllString(cleanLine, ""), "\u00a0", " "))
	if tr == "" {
		return "", cleanLine, false
	}
	for _, pfx := range []string{"● ", "○ ", "• ", "◦ "} {
		if strings.HasPrefix(tr, pfx) {
			body := strings.TrimSpace(strings.TrimPrefix(tr, pfx))
			if body != "" {
				return body, cleanLine, true
			}
		}
	}
	return "", cleanLine, false
}

func parseOrcaBoxTableCells(s string) ([]string, bool) {
	clean := orcaAnsiRe.ReplaceAllString(s, "")
	if !strings.Contains(clean, "│") {
		return nil, false
	}
	tr := strings.TrimSpace(clean)
	if tr == "" || strings.Trim(tr, "-─━═_+┼┬┴├┤╠╣┌┐└┘╭╮╰╯│| ") == "" {
		return nil, false
	}
	if strings.HasPrefix(tr, "│") && strings.HasSuffix(tr, "│") && len(tr) >= len("││") {
		tr = strings.TrimSuffix(strings.TrimPrefix(tr, "│"), "│")
	}
	parts := strings.Split(tr, "│")
	if len(parts) < 2 {
		return nil, false
	}
	cells := make([]string, len(parts))
	nonEmpty := 0
	for i, p := range parts {
		c := strings.Join(strings.Fields(p), " ")
		cells[i] = c
		if c != "" {
			nonEmpty++
		}
	}
	if nonEmpty == 0 {
		return nil, false
	}
	return cells, true
}

func isOrcaTableSepLine(s string) bool {
	tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(s, ""))
	if tr == "" || !strings.ContainsAny(tr, "┼╪╬+") {
		return false
	}
	return strings.Trim(tr, "-─━═_+┼╪╬┬┴├┤╠╣│| ") == ""
}

func commonPrefixRuneCount(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	n := min(len(ra), len(rb))
	i := 0
	for i < n && ra[i] == rb[i] {
		i++
	}
	return i
}

func normalizeOrcaAnchorLine(s string) string {
	key, clean, ok := normalizeOrcaBlinkingLineKey(s)
	if ok {
		return "● " + stripOrcaElapsedTimerSuffix(key)
	}
	tr := strings.TrimSpace(clean)
	if isOrcaBrailleSpinnerLine(tr) {
		_, sz := utf8.DecodeRuneInString(tr)
		return "⠋ " + strings.Join(strings.Fields(stripOrcaElapsedTimerSuffix(strings.TrimSpace(tr[sz:]))), " ")
	}
	if cells, isTbl := parseOrcaBoxTableCells(clean); isTbl {
		return strings.Join(cells, " │ ")
	}
	return tr
}

var (
	orcaBareElapsedRe      = regexp.MustCompile(`(?i)(?:\s+(?:\d+h\s*)?(?:\d+m\s*)?\d+(?:\.\d+)?s)+\s*$`)
	orcaParenElapsedRe     = regexp.MustCompile(`(?i)\s*\((?:\d+h\s*)?(?:\d+m\s*)?\d+(?:\.\d+)?s[^)]*\)\s*$`)
	orcaForElapsedRe       = regexp.MustCompile(`(?i)\bfor\s+(?:\d+m\s*)?\d+(?:\.\d+)?s(?:,\s*[\d.,]+k?\s*tokens?)?\s*$`)
	orcaChecklistStepsRe   = regexp.MustCompile(`(?i)\b\d+/\d+\s+steps\s*·`)
	orcaWrappedEllipsisEnd = regexp.MustCompile(`(?i)(?:\.{2,}|…)(?:\s+(?:\d+h\s*)?(?:\d+m\s*)?\d+(?:\.\d+)?s)?\s*$`)
)

func isOrcaBrailleSpinnerLine(tr string) bool {
	r, sz := utf8.DecodeRuneInString(tr)
	if r < 0x2800 || r > 0x28FF {
		return false
	}
	rest := tr[sz:]
	if len(rest) == 0 || (rest[0] != ' ' && rest[0] != '\t') {
		return false
	}
	body := strings.TrimSpace(rest)
	if body == "" || orcaChecklistStepsRe.MatchString(body) {
		return false
	}
	return true
}

func containsOrcaBrailleSpinner(s string) bool {
	for _, r := range s {
		if r >= 0x2800 && r <= 0x28FF {
			return true
		}
	}
	return false
}

func stripOrcaElapsedTimerSuffix(s string) string {
	s = orcaParenElapsedRe.ReplaceAllString(s, "")
	s = orcaForElapsedRe.ReplaceAllString(s, "")
	s = orcaBareElapsedRe.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

func isOrcaEphemeralSpinnerBody(body string) bool {
	low := strings.ToLower(stripOrcaElapsedTimerSuffix(body))
	low = strings.TrimRight(low, ".…")
	switch low {
	case "running command", "running commands", "running", "thinking", "working",
		"generating", "loading", "streaming", "executing command", "executing",
		"editing files", "reading file", "reading files", "searching", "calling tool",
		"calling mcp tool", "calling mcp tools", "exploring":
		return true
	}
	if strings.HasPrefix(low, "reading file...") || strings.HasPrefix(low, "reading files...") {
		return true
	}
	return isOrcaCallingMCPPartialFragment(strings.ToLower(strings.TrimSpace(stripOrcaElapsedTimerSuffix(body))))
}

// isOrcaCallingMCPPartialFragment detects chopped ConPTY partial cursor-overwrite remnants
// of Antigravity CLI's `Calling MCP tool...` spinner (e.g. `CP too`, `Calling MC`, `Calling MCP t`,
// `ling M`, `MCP to`, `tool.`, `tool..`, `ol..`, `ool...`).
func isOrcaCallingMCPPartialFragment(low string) bool {
	low = strings.TrimSpace(low)
	if len(low) < 3 || len(low) > 22 {
		return false
	}
	switch low {
	case "calling mcp tool", "calling mcp tool.", "calling mcp tool..", "calling mcp tool...", "calling mcp tool…",
		"calling mc", "calling mcp", "calling mcp t", "calling mcp to", "calling mcp too",
		"cp too", "cp tool", "mcp to", "mcp too", "mcp tool",
		"ling m", "ling mc", "ling mcp",
		"tool.", "tool..", "tool...", "ool.", "ool..", "ool...", "ol.", "ol..", "ol...":
		return true
	}
	return false
}

func isOrcaThoughtFinalLine(tr string) bool {
	for _, pfx := range []string{"● Thought for", "○ Thought for", "▸ Thought for", "▾ Thought for"} {
		if strings.HasPrefix(tr, pfx) {
			return true
		}
	}
	return false
}

func isOrcaActiveRunningCmdLine(tr string) bool {
	tr = strings.ReplaceAll(tr, "\u00a0", " ")
	for _, pfx := range []string{"● Running (", "○ Running (", "● Running(", "○ Running(", "• Running (", "◦ Running (", "• Running ", "◦ Running "} {
		if strings.HasPrefix(tr, pfx) {
			return true
		}
	}
	return false
}

func isOrcaFinalRanCmdLine(tr string) bool {
	tr = strings.ReplaceAll(tr, "\u00a0", " ")
	for _, pfx := range []string{"● Ran (", "● Ran(", "○ Ran (", "○ Ran(", "● Ran ", "○ Ran ", "• Ran ", "◦ Ran ", "• Ran(", "◦ Ran("} {
		if strings.HasPrefix(tr, pfx) {
			return true
		}
	}
	return false
}

func isOrcaActiveCallingToolLine(tr string) bool {
	tr = strings.ReplaceAll(tr, "\u00a0", " ")
	for _, pfx := range []string{"● Calling ", "○ Calling ", "• Calling ", "◦ Calling "} {
		if strings.HasPrefix(tr, pfx) {
			return true
		}
	}
	return false
}

func isOrcaFinalCalledToolLine(tr string) bool {
	tr = strings.ReplaceAll(tr, "\u00a0", " ")
	for _, pfx := range []string{"● Called ", "○ Called ", "• Called ", "◦ Called "} {
		if strings.HasPrefix(tr, pfx) {
			return true
		}
	}
	return false
}

func isOrcaWrappedSpinnerCont(tr string) bool {
	if tr == "" {
		return false
	}
	r, _ := utf8.DecodeRuneInString(tr)
	if r >= 0x2800 && r <= 0x28FF {
		return false
	}
	switch r {
	case '●', '○', '◯', '▸', '▾', '✓', '✔', '✗', '✘', '>', '❯', '│', '├', '└', '╰', '╭', '┌', '─', '━', '═', '#', '`', '~':
		return false
	}
	return orcaWrappedEllipsisEnd.MatchString(tr)
}

// collapseOrcaBlinkingToolLineDuplicates collapses consecutive redraws of blinking `●` / `○` active
// tool/timer lines, ticking Braille-spinner thought/progress frames (`1s..7s` -> latest or dropped once
// `○ Thought for ...` completes), buried `⠋ Running command... Ns` spinners, and in-progress
// `●/○ Running (...)` lines superseded by `● Ran ...`.
func collapseOrcaBlinkingToolLineDuplicates(lines []string) []string {
	if len(lines) < 2 {
		return lines
	}
	plainTrim := func(s string) string {
		if strings.IndexByte(s, 0x1b) < 0 {
			return strings.TrimSpace(s)
		}
		return strings.TrimSpace(orcaAnsiRe.ReplaceAllString(s, ""))
	}
	out := make([]string, 0, len(lines))
	lastKey := ""
	lastStart := -1
	lastLen := 0
	lastWasBraille := false

	trimTailBlanks := func(stopAt int) {
		for len(out) > stopAt {
			tailTr := plainTrim(out[len(out)-1])
			if tailTr == "" || tailTr == "●" || tailTr == "○" {
				out = out[:len(out)-1]
			} else {
				break
			}
		}
	}

	for i := 0; i < len(lines); i++ {
		raw := cleanOrcaExpandSuffix(lines[i])
		tr := plainTrim(raw)

		// 1. Braille spinner lines (single-line or 2-line wrapped thought/status preview)
		if isOrcaBrailleSpinnerLine(tr) {
			_, sz := utf8.DecodeRuneInString(tr)
			chunk := []string{raw}
			joined := strings.TrimSpace(tr[sz:])
			if i+1 < len(lines) && !orcaWrappedEllipsisEnd.MatchString(tr) {
				nextTr := plainTrim(lines[i+1])
				if isOrcaWrappedSpinnerCont(nextTr) {
					chunk = append(chunk, lines[i+1])
					joined = joined + " " + nextTr
					i++
				}
			}
			bKey := "braille:" + strings.Join(strings.Fields(stripOrcaElapsedTimerSuffix(joined)), " ")
			if bKey == lastKey && lastStart >= 0 && lastStart+lastLen <= len(out) {
				trimTailBlanks(lastStart + lastLen)
				out = append(out[:lastStart], chunk...)
				lastLen = len(chunk)
				continue
			}
			lastKey = bKey
			lastStart = len(out)
			lastLen = len(chunk)
			lastWasBraille = true
			out = append(out, chunk...)
			continue
		}

		// 2. Finalized Thought line supersedes immediately preceding Braille-spinner thought preview
		if isOrcaThoughtFinalLine(tr) && lastWasBraille && lastStart >= 0 && lastStart+lastLen <= len(out) {
			onlyBlanks := true
			for q := lastStart + lastLen; q < len(out); q++ {
				qt := plainTrim(out[q])
				if qt != "" && qt != "●" && qt != "○" {
					onlyBlanks = false
					break
				}
			}
			if onlyBlanks {
				out = out[:lastStart]
			}
			lastKey = ""
			lastStart = -1
			lastLen = 0
			lastWasBraille = false
		}

		// 3. Finalized `● Ran ...` / `● Called ...` supersedes immediately preceding `●/○ Running (...)` / `Calling ...` + transient `Running command...` spinners
		if isOrcaFinalRanCmdLine(tr) || isOrcaFinalCalledToolLine(tr) {
			isRan := isOrcaFinalRanCmdLine(tr)
			scan := len(out) - 1
			foundSuperseded := false
			for scan >= 0 {
				st := plainTrim(out[scan])
				if st == "" || st == "●" || st == "○" {
					scan--
					continue
				}
				if isOrcaBrailleSpinnerLine(st) {
					_, sz := utf8.DecodeRuneInString(st)
					if isOrcaEphemeralSpinnerBody(strings.TrimSpace(st[sz:])) {
						scan--
						foundSuperseded = true
						continue
					}
				}
				if (isRan && isOrcaActiveRunningCmdLine(st)) || (!isRan && isOrcaActiveCallingToolLine(st)) {
					scan--
					foundSuperseded = true
					continue
				}
				break
			}
			if foundSuperseded {
				out = out[:scan+1]
			}
			lastKey = ""
			lastStart = -1
			lastLen = 0
			lastWasBraille = false
		}

		key, clean, isBlink := normalizeOrcaBlinkingLineKey(raw)
		if isBlink {
			bKey := "dot:" + stripOrcaElapsedTimerSuffix(key)
			if bKey == lastKey && lastStart >= 0 && lastLen == 1 {
				trimTailBlanks(lastStart + 1)
				if strings.HasPrefix(tr, "● ") || !strings.HasPrefix(plainTrim(out[lastStart]), "● ") {
					out[lastStart] = clean
				}
				continue
			}
			lastKey = bKey
			lastStart = len(out)
			lastLen = 1
			lastWasBraille = false
			out = append(out, clean)
			continue
		}
		if tr == "" || tr == "●" || tr == "○" {
			out = append(out, clean)
			continue
		}
		lastKey = ""
		lastStart = -1
		lastLen = 0
		lastWasBraille = false
		out = append(out, clean)
	}

	// 4. Collapse duplicated short-prompt + live-spinner redraw stacks (`> 可以，补上。\n[spinner]\n> 可以，补上。\n[spinner 2s]` -> keep ONLY the latest copy!)
	normPromptTr := func(s string) string {
		return strings.TrimSpace(strings.ReplaceAll(s, "\u00a0", " "))
	}
	stripPromptGlyph := func(tr string) string {
		for _, pfx := range []string{"> ", "❯ ", "› "} {
			if strings.HasPrefix(tr, pfx) {
				return strings.TrimSpace(strings.TrimPrefix(tr, pfx))
			}
		}
		if strings.HasPrefix(tr, "›") && len(tr) > len("›") {
			return strings.TrimSpace(strings.TrimPrefix(tr, "›"))
		}
		return ""
	}
	isPromptLine := func(tr string) bool {
		t := normPromptTr(tr)
		return stripPromptGlyph(t) != "" && len([]rune(t)) >= 3
	}
	dedupPrompt := make([]string, 0, len(out))
	for i := 0; i < len(out); i++ {
		tr := normPromptTr(plainTrim(out[i]))
		if isPromptLine(tr) {
			pBody := stripPromptGlyph(tr)
			// Scan forward over ONLY blanks and transient spinner lines (Braille, Claude, or Codex `• Working (...)`)
			// to see if the SAME prompt repeats immediately with zero real assistant output in between!
			j := i + 1
			sawOnlyTransient := true
			steps := 0
			for j < len(out) && steps < 10 {
				jt := normPromptTr(plainTrim(out[j]))
				if jt == "" {
					j++
					steps++
					continue
				}
				if jb := stripPromptGlyph(jt); jb != "" && jb == pBody {
					// Duplicate prompt stack detected: skip the earlier transient copy [i .. j-1]!
					break
				}
				if isOrcaBrailleSpinnerLine(jt) || isOrcaClaudeSpinnerStatusLine(jt) {
					j++
					steps++
					if j < len(out) && !orcaWrappedEllipsisEnd.MatchString(jt) && isOrcaWrappedSpinnerCont(plainTrim(out[j])) {
						j++
						steps++
					}
					continue
				}
				sawOnlyTransient = false
				break
			}
			if sawOnlyTransient && j < len(out) && stripPromptGlyph(normPromptTr(plainTrim(out[j]))) == pBody {
				i = j - 1 // loop i++ lands on j (the newer copy)
				continue
			}
		}
		dedupPrompt = append(dedupPrompt, out[i])
	}
	out = dedupPrompt

	// 5. Strip redundant interactive CLI Question TUI widgets (`Question` / `Question N/M: ...` + numbered options + `↑/↓ Navigate · ... · esc Skip`)
	//    because StarHelm presents interactive questions cleanly via the Centered Decision Modal & 1-row cp-dock!
	out = stripOrcaInteractiveQuestionBlocks(out)

	// 6. Collapse consecutive duplicate checklist overflow markers (`⋮ 2 more` stacked 10x+ -> 1)
	//    and strip buried ephemeral `Running command... [Ns]` spinners (keep only if it is the live active tail line!)
	lastNonBlank := len(out) - 1
	for lastNonBlank >= 0 && plainTrim(out[lastNonBlank]) == "" {
		lastNonBlank--
	}
	finalOut := make([]string, 0, len(out))
	lastWasMore := false
	for i, ln := range out {
		tr := plainTrim(ln)
		if isOrcaChecklistMoreLine(tr) {
			if lastWasMore {
				continue
			}
			lastWasMore = true
			finalOut = append(finalOut, ln)
			continue
		}
		if tr != "" {
			lastWasMore = false
		}
		if i < lastNonBlank {
			if isOrcaBrailleSpinnerLine(tr) {
				_, sz := utf8.DecodeRuneInString(tr)
				if isOrcaEphemeralSpinnerBody(strings.TrimSpace(tr[sz:])) {
					continue
				}
			}
		}
		finalOut = append(finalOut, ln)
	}
	return finalOut
}

var (
	orcaTUIQuestionHeaderRe  = regexp.MustCompile(`(?i)^(?:Question\s+\d+/\d+\s*[:：]|\?\s+\S)`)
	orcaTUIQuestionOptRe     = regexp.MustCompile(`^(?:[>❯●○]\s*)?\d+\.\s+(?:\[[ xX✓✔]\]\s*)?\S`)
	orcaTUIQuestionNavHintRe = regexp.MustCompile(`(?i)(?:↑/↓\s*Navigate|enter\s+(?:Submit|Select)|esc\s+Skip|Enter\s+to\s+select|Esc\s+to\s+cancel|Space\s+to\s+toggle)`)
)

func isOrcaBoxBorderLine(tr string) bool {
	if isOrcaFullWidthRuleLine(tr) {
		return true
	}
	if len(tr) < 10 {
		return false
	}
	return (strings.HasPrefix(tr, "╭") && strings.HasSuffix(tr, "╮")) ||
		(strings.HasPrefix(tr, "┌") && strings.HasSuffix(tr, "┐")) ||
		(strings.HasPrefix(tr, "╰") && strings.HasSuffix(tr, "╯")) ||
		(strings.HasPrefix(tr, "└") && strings.HasSuffix(tr, "┘"))
}

// stripOrcaInteractiveQuestionBlocks removes historical (buried/already-answered) interactive TUI
// Question menus from merged/displayed terminal history. Live trailing Question blocks at the bottom
// of the screen are intentionally preserved so the frontend can hide them when the external modal
// intercepted them (`activeCheckpoint != nil`) and still render them if it did NOT intercept them.
func stripOrcaInteractiveQuestionBlocks(lines []string) []string {
	if len(lines) < 2 {
		return lines
	}
	plainTrim := func(s string) string {
		if strings.IndexByte(s, 0x1b) >= 0 {
			s = orcaAnsiRe.ReplaceAllString(s, "")
		}
		tr := strings.TrimSpace(s)
		if strings.HasPrefix(tr, "│") && strings.HasSuffix(tr, "│") && len(tr) >= len("││") {
			tr = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(tr, "│"), "│"))
		} else if strings.HasPrefix(tr, "║") && strings.HasSuffix(tr, "║") && len(tr) >= len("║║") {
			tr = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(tr, "║"), "║"))
		}
		return tr
	}
	mainPart, _ := splitOrcaScreenFooter(lines)
	mainLen := len(mainPart)
	if mainLen < 2 {
		return lines
	}
	drop := make([]bool, len(lines))
	anyDropped := false
	for i := 0; i < mainLen; i++ {
		tr := plainTrim(lines[i])
		if !orcaTUIQuestionHeaderRe.MatchString(tr) {
			continue
		}
		// Scan forward up to 36 lines for numbered options, Write-in..., and/or interactive nav footer
		endIdx := i
		hasOpt := false
		hasTuiMarker := false
		for j := i + 1; j < mainLen && j-i <= 36; j++ {
			tj := plainTrim(lines[j])
			if tj == "" {
				continue
			}
			if isOrcaBoxBorderLine(tj) {
				endIdx = j
				if hasTuiMarker {
					break
				}
				continue
			}
			if orcaTUIQuestionNavHintRe.MatchString(tj) {
				hasTuiMarker = true
				endIdx = j
				// Consume optional closing rule/box border right after nav hint
				if j+1 < mainLen && isOrcaBoxBorderLine(plainTrim(lines[j+1])) {
					endIdx = j + 1
				}
				break
			}
			if orcaTUIQuestionOptRe.MatchString(tj) {
				hasOpt = true
				if strings.HasPrefix(tj, ">") || strings.HasPrefix(tj, "❯") || strings.Contains(tj, "Write-in...") || strings.Contains(tj, "(Recommended)") || strings.Contains(tj, "[ ]") || strings.Contains(tj, "[x]") {
					hasTuiMarker = true
				}
				endIdx = j
				continue
			}
			// Wrapped continuation line of a multi-line Question prompt or option (never absorb new turn/tool/thought markers!)
			if strings.HasPrefix(tj, "● ") || strings.HasPrefix(tj, "○ ") || strings.HasPrefix(tj, "▸ ") || strings.HasPrefix(tj, "▾ ") || isOrcaBrailleSpinnerLine(tj) || isOrcaLiveStepsHeaderLine(tj) || orcaTUIQuestionHeaderRe.MatchString(tj) {
				break
			}
			if !hasOpt && j-i <= 6 {
				endIdx = j
				continue
			}
			if hasOpt && !strings.HasPrefix(tj, "> ") && !strings.HasPrefix(tj, "❯ ") {
				endIdx = j
				continue
			}
			break
		}
		if hasOpt && hasTuiMarker {
			// Only strip buried/historical Question widgets (substantive content already appeared after them).
			// Preserve a live trailing Question widget at the bottom so the UI can decide based on activeCheckpoint!
			hasSubstantiveAfter := false
			for m := endIdx + 1; m < mainLen; m++ {
				tm := plainTrim(lines[m])
				if tm != "" && !isOrcaBoxBorderLine(tm) {
					hasSubstantiveAfter = true
					break
				}
			}
			if !hasSubstantiveAfter {
				i = endIdx
				continue
			}
			startIdx := i
			// Also strip immediately preceding standalone "Question" label and horizontal rule/box dividers
			for k := i - 1; k >= max(0, i-4); k-- {
				tk := plainTrim(lines[k])
				if tk == "" || isOrcaBoxBorderLine(tk) || strings.EqualFold(tk, "Question") {
					startIdx = k
				} else {
					break
				}
			}
			for k := startIdx; k <= endIdx; k++ {
				drop[k] = true
			}
			anyDropped = true
			i = endIdx
		}
	}
	if !anyDropped {
		return lines
	}
	out := make([]string, 0, len(lines))
	for i, ln := range lines {
		if !drop[i] {
			out = append(out, ln)
		}
	}
	return out
}

func isOrcaFullWidthRuleLine(tr string) bool {
	if tr == "" {
		return false
	}
	cnt := 0
	for _, r := range tr {
		// Only match Unicode box horizontal rules used by real CLI input borders — never ASCII `---` Markdown dividers.
		if r != '─' && r != '━' && r != '═' {
			return false
		}
		cnt++
	}
	return cnt >= 20
}

// stripOrcaInputBoxFooter detects a live CLI bottom input box enclosed by two full-width horizontal rules
// (e.g. "───── / > unsent draft... / 1. ... / ─────" directly above the status bar) so typing in Orca
// never leaks into permanent scrollback history or renders as a sent user prompt.
func stripOrcaInputBoxFooter(lines []string, cut int, sawBottomRule bool) int {
	if !sawBottomRule || cut <= 1 {
		return cut
	}
	limit := max(0, cut-40)
	topRuleIdx := -1
	for j := cut - 1; j >= limit; j-- {
		tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(lines[j], ""))
		if isOrcaFullWidthRuleLine(tr) {
			topRuleIdx = j
			break
		}
	}
	if topRuleIdx < 0 {
		return cut
	}
	firstInner := -1
	for k := topRuleIdx + 1; k < cut; k++ {
		tr := strings.TrimSpace(strings.ReplaceAll(orcaAnsiRe.ReplaceAllString(lines[k], ""), "\u00a0", " "))
		if tr == "" {
			continue
		}
		if firstInner < 0 {
			firstInner = k
			if !strings.HasPrefix(tr, ">") && !strings.HasPrefix(tr, "❯") && !strings.HasPrefix(tr, "›") {
				return cut
			}
			// Must be bare prompt (`>` / `❯` / `›`) or prompt followed by whitespace (`> draft...`)
			if len(tr) > 1 {
				rest := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(tr, ">"), "❯"), "›")
				if rest != "" && rest[0] != ' ' && rest[0] != '\t' {
					return cut
				}
			}
		}
		// Never swallow actual assistant/tool conversation output
		for _, marker := range []string{"● Ran ", "● Ran(", "● Read ", "● Read(", "● Called ", "● Used ", "● Explored ", "• Ran ", "• Explored ", "• Edited ", "▸ Thought", "○ Thought"} {
			if strings.HasPrefix(tr, marker) {
				return cut
			}
		}
	}
	if firstInner < 0 {
		return cut
	}
	return topRuleIdx
}

func isOrcaInlineActionChrome(s string) bool {
	tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(s, ""))
	if tr == "" {
		return false
	}
	compactLow := strings.Join(strings.Fields(strings.ToLower(tr)), " ")
	if len([]rune(compactLow)) > 40 {
		return false
	}
	if strings.HasPrefix(compactLow, "[") && strings.HasSuffix(compactLow, "]") {
		if strings.Contains(compactLow, "copy reply") || strings.Contains(compactLow, "⧉ copy") || compactLow == "[ copy ]" || compactLow == "[copy]" {
			return true
		}
	}
	return false
}

func isClaudeCustomStatusBarLine(compactLow string) bool {
	if len([]rune(compactLow)) > 220 {
		return false
	}
	return strings.HasPrefix(compactLow, "model:") && strings.Contains(compactLow, "|") &&
		(strings.Contains(compactLow, "ctx:") || strings.Contains(compactLow, "context:") || strings.Contains(compactLow, "⎇") || strings.Contains(compactLow, "routing group"))
}

func isOrcaHintOrModeLine(tr string) bool {
	tr = strings.TrimSpace(orcaAnsiRe.ReplaceAllString(tr, ""))
	if tr == "" {
		return false
	}
	compactLow := strings.Join(strings.Fields(strings.ToLower(tr)), " ")
	if len([]rune(compactLow)) > 220 {
		return false
	}
	if isClaudeCustomStatusBarLine(compactLow) {
		return true
	}
	for _, kw := range []string{"? for shortcuts", "esc to cancel", "esc to interrupt", "shift+tab", "bypass permissions", "ctrl+c to", "press up to edit", "press esc again", "press ctrl+c again", "double-tap esc"} {
		if strings.Contains(compactLow, kw) && !strings.ContainsAny(tr, "。，！？") {
			return true
		}
	}
	for _, pfx := range []string{"auto ·", "plan ·", "default ·", "request-review ·", "ask ·", "accept edits ·"} {
		if strings.HasPrefix(compactLow, pfx) {
			return true
		}
	}
	return false
}

func isOrcaWrappedHintContinuation(tr string) bool {
	tr = strings.TrimSpace(orcaAnsiRe.ReplaceAllString(tr, ""))
	r := []rune(tr)
	if len(r) == 0 || len(r) > 80 {
		return false
	}
	if strings.ContainsAny(tr, "。！？") || isOrcaFullWidthRuleLine(tr) {
		return false
	}
	switch r[0] {
	case '>', '❯', '●', '○', '✓', '✔', '▸', '▾', '#', '`', '|', '│', '┌', '╭', '└', '╰':
		return false
	}
	if strings.Contains(tr, "·") {
		return true
	}
	if len(r) > 32 {
		return false
	}
	for _, ch := range r {
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') ||
			ch == ' ' || ch == '(' || ch == ')' || ch == '_' || ch == '.' || ch == '/' || ch == '+' || ch == '-') {
			return false
		}
	}
	return true
}

func isOrcaLiveBgTaskHeaderLine(tr string) bool {
	tr = strings.TrimSpace(orcaAnsiRe.ReplaceAllString(tr, ""))
	tr = strings.TrimLeft(tr, "│| ")
	if strings.HasPrefix(tr, "●") {
		tr = strings.TrimSpace(strings.TrimPrefix(tr, "●"))
	} else if strings.HasPrefix(tr, "○") {
		tr = strings.TrimSpace(strings.TrimPrefix(tr, "○"))
	} else {
		return false
	}
	// Matches Antigravity CLI background task / timer row: "[HH:MM:SS] ..."
	if len(tr) < 12 || tr[0] != '[' || tr[9] != ']' || tr[3] != ':' || tr[6] != ':' {
		return false
	}
	for _, idx := range []int{1, 2, 4, 5, 7, 8} {
		if tr[idx] < '0' || tr[idx] > '9' {
			return false
		}
	}
	return strings.TrimSpace(tr[10:]) != ""
}

// stripOrcaLiveBgTaskFooter peels a single- or multi-line wrapped live background task row
// (e.g. "● [19:00:12] $wt = '...'; mvn -f ...\n  Dsurefire... running") directly below the live input box.
func stripOrcaLiveBgTaskFooter(lines []string, cut int) int {
	if cut <= 0 {
		return cut
	}
	plainOf := func(s string) string {
		return strings.TrimSpace(orcaAnsiRe.ReplaceAllString(s, ""))
	}
	last := plainOf(lines[cut-1])
	if last == "" {
		return cut
	}
	if isOrcaLiveBgTaskHeaderLine(last) {
		return cut - 1
	}
	// Multi-line wrapped background task: scan upward up to 6 lines for the `● [HH:MM:SS]` header.
	lowLast := strings.ToLower(last)
	if !strings.HasSuffix(lowLast, "running") && !strings.HasSuffix(lowLast, "running...") && !strings.Contains(lowLast, "timer running") {
		return cut
	}
	minIdx := max(0, cut-7)
	for j := cut - 2; j >= minIdx; j-- {
		tj := plainOf(lines[j])
		if tj == "" || isOrcaFullWidthRuleLine(tj) || strings.HasPrefix(tj, ">") || strings.HasPrefix(tj, "❯") {
			break
		}
		if isOrcaLiveBgTaskHeaderLine(tj) {
			return j
		}
	}
	return cut
}

func splitOrcaScreenFooter(lines []string) (mainLines []string, footerLines []string) {
	plainOf := func(s string) string {
		return strings.TrimSpace(orcaAnsiRe.ReplaceAllString(s, ""))
	}
	end := len(lines)
	for end > 0 && plainOf(lines[end-1]) == "" {
		end--
	}
	cut := end
	sawBottomRule := false
	for cut > 0 {
		tr := plainOf(lines[cut-1])
		if tr == "" {
			cut--
			continue
		}
		if isOrcaFullWidthRuleLine(tr) {
			sawBottomRule = true
			cut--
			continue
		}
		if isOrcaFooterOrChrome(tr) {
			cut--
			continue
		}
		// Peel right-indented bare ConPTY cursor-positioned numeric/percent status residue
		// (e.g. "                 8" or "         17.1%") sitting directly in the footer tail.
		if isOrcaCursorResidueStatusLine(lines[cut-1]) {
			cut--
			continue
		}
		if isOrcaWrappedHintContinuation(tr) {
			hIdx := -1
			for back := 1; back <= 2 && cut-1-back >= 0; back++ {
				candIdx := cut - 1 - back
				candTr := plainOf(lines[candIdx])
				if candTr == "" || isOrcaFullWidthRuleLine(candTr) {
					break
				}
				if isOrcaHintOrModeLine(candTr) {
					hIdx = candIdx
					break
				}
				if !isOrcaWrappedHintContinuation(candTr) {
					break
				}
			}
			if hIdx >= 0 {
				cut = hIdx
				continue
			}
		}
		if nextCut := stripOrcaLiveBgTaskFooter(lines, cut); nextCut < cut {
			cut = nextCut
			sawBottomRule = false
			continue
		}
		if sawBottomRule {
			boxCut := stripOrcaInputBoxFooter(lines, cut, true)
			if boxCut < cut {
				cut = boxCut
				sawBottomRule = false
				continue
			}
			sawBottomRule = false
		} else if cut < end && (tr == ">" || tr == "❯" || tr == "›") {
			// Peel bare idle prompt directly above Claude Code / Codex status bars even without horizontal rules.
			cut--
			continue
		}
		nextCut := stripOrcaLiveSubagentFooter(lines, cut)
		if nextCut < cut {
			cut = nextCut
			continue
		}
		nextCut = stripOrcaLiveChecklistFooter(lines, cut)
		if nextCut < cut {
			cut = nextCut
			continue
		}
		break
	}
	for cut > 0 && plainOf(lines[cut-1]) == "" {
		cut--
	}
	return lines[:cut], lines[cut:end]
}

func isMeaningfulAnchorLine(s string) bool {
	tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(s, ""))
	if len([]rune(tr)) < 4 {
		return false
	}
	if isOrcaFooterOrChrome(tr) {
		return false
	}
	trimmedRule := strings.Trim(tr, "-─━═_+┼╪╬┬┴├┤╠╣┌┐└┘╭╮╰╯│| ")
	return len([]rune(trimmedRule)) >= 3
}

// stripOrcaSpinnerPrefix removes leading ANSI sequences, whitespace, and Braille/TUI spinner glyphs
// (e.g. "⢿  Working...", "⠋ Thinking...") so transient streaming rows match cleanly regardless of frame.
func stripOrcaSpinnerPrefix(s string) string {
	clean := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(s, ""))
	return strings.TrimSpace(strings.TrimLeftFunc(clean, func(r rune) bool {
		return r == ' ' || r == '\t' || (r >= 0x2800 && r <= 0x28FF) ||
			r == '◐' || r == '◓' || r == '◑' || r == '◒' || r == '◴' || r == '◷' || r == '◶' || r == '◵' ||
			r == '✳' || r == '✻' || r == '✽' || r == '✶' || r == '✢'
	}))
}

// isOrcaTransientStreamingLine detects ephemeral CLI streaming status rows ("Generating...",
// "⢿  Working...", "└ Tip: ...", truncated ConPTY redraw remnants like "ating..", "Thinking...",
// "⣿ Calling MCP tool...", "○ Calling MCP tool...", "⣿ Reading file...<garbled>")
// that must not poison overlap alignment or persist as permanent duplicate noise in scrollback history.
func isOrcaTransientStreamingLine(tr string) bool {
	plain := strings.TrimSpace(strings.ReplaceAll(orcaAnsiRe.ReplaceAllString(tr, ""), "\u00a0", " "))
	if plain == "" {
		return false
	}
	if isOrcaClaudeSpinnerStatusLine(plain) {
		return true
	}
	hasBraille := isOrcaBrailleSpinnerLine(plain)
	hasBullet := strings.HasPrefix(plain, "● ") || strings.HasPrefix(plain, "○ ") || strings.HasPrefix(plain, "• ") || strings.HasPrefix(plain, "◦ ")
	stripped := plain
	if hasBullet {
		_, sz := utf8.DecodeRuneInString(plain)
		stripped = strings.TrimSpace(plain[sz:])
	}
	low := strings.ToLower(stripOrcaSpinnerPrefix(stripped))
	low = strings.TrimSpace(stripOrcaElapsedTimerSuffix(low))
	if low == "" {
		return false
	}
	switch low {
	case "generating...", "generating…", "thinking...", "thinking…", "working...", "working…",
		"loading...", "loading…", "running...", "running…", "running command...", "running command…",
		"running commands...", "running commands…", "streaming...", "streaming…",
		"calling mcp tool", "calling mcp tool.", "calling mcp tool..", "calling mcp tool...", "calling mcp tool…",
		"calling tool...", "calling tool…", "reading file...", "reading file…", "reading files...", "reading files…",
		"ating...", "ating..", "erating...", "erating..", "nerating...", "nerating..":
		return true
	}
	if hasBraille {
		if strings.HasPrefix(low, "reading file...") || strings.HasPrefix(low, "reading files...") ||
			strings.HasPrefix(low, "calling mcp") || isOrcaCallingMCPPartialFragment(low) {
			return true
		}
	}
	if hasBullet && isOrcaCallingMCPPartialFragment(low) {
		return true
	}
	if len([]rune(low)) <= 120 {
		if strings.HasPrefix(low, "└ tip:") ||
			strings.HasPrefix(low, "working ·") ||
			strings.HasPrefix(low, "thinking ·") ||
			strings.HasPrefix(low, "generating ·") {
			return true
		}
	}
	return false
}

func isOrcaToolSpinnerContextLine(plain string) bool {
	if plain == "" {
		return false
	}
	if isOrcaBrailleSpinnerLine(plain) || isOrcaTransientStreamingLine(plain) {
		return true
	}
	low := strings.ToLower(plain)
	return strings.HasPrefix(plain, "● ") || strings.HasPrefix(plain, "○ ") ||
		strings.Contains(low, "calling mcp") || strings.Contains(low, "exploring ") || strings.Contains(low, "called ")
}

func stripOrcaTransientStreamingLines(lines []string) []string {
	plains := make([]string, len(lines))
	for i, ln := range lines {
		plains[i] = strings.TrimSpace(orcaAnsiRe.ReplaceAllString(ln, ""))
	}
	hasNearbyToolSpinner := func(idx int) bool {
		seen := 0
		for j := idx - 1; j >= 0 && seen < 4; j-- {
			if plains[j] == "" {
				continue
			}
			seen++
			if isOrcaToolSpinnerContextLine(plains[j]) {
				return true
			}
		}
		seen = 0
		for j := idx + 1; j < len(plains) && seen < 4; j++ {
			if plains[j] == "" {
				continue
			}
			seen++
			if isOrcaToolSpinnerContextLine(plains[j]) {
				return true
			}
		}
		return false
	}
	out := make([]string, 0, len(lines))
	for i, ln := range lines {
		p := plains[i]
		if isOrcaTransientStreamingLine(ln) {
			continue
		}
		if (p == "●" || p == "○") && hasNearbyToolSpinner(i) {
			continue
		}
		if p != "" && isOrcaCallingMCPPartialFragment(strings.ToLower(p)) && hasNearbyToolSpinner(i) {
			continue
		}
		out = append(out, ln)
	}
	return out
}

func isOrcaNonCodeTurnBoundary(ln string) bool {
	tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(ln, ""))
	if tr == "" {
		return false
	}
	if isOrcaFullWidthRuleLine(tr) {
		return true
	}
	for _, pfx := range []string{"> ", "❯ ", "● ", "○ ", "▸ ", "▾ ", "✓ ", "✔ ", "• ", "│ "} {
		if strings.HasPrefix(tr, pfx) {
			return true
		}
	}
	return false
}

// spliceOrcaMainSafe joins prevPrefix + newSuffix while guaranteeing Markdown code-fence parity:
// if prevPrefix ends inside an open fenced block (e.g. ```java from a transcript) and newSuffix
// comes from rendered live TUI output (which omits ``` closers), emit a matching closing fence
// before non-code prose/bullets/prompts so the unclosed fence can never swallow the rest of the chat.
func spliceOrcaMainSafe(prevPrefix, newSuffix []string) []string {
	if len(prevPrefix) == 0 || len(newSuffix) == 0 {
		out := make([]string, 0, len(prevPrefix)+len(newSuffix))
		out = append(out, prevPrefix...)
		out = append(out, newSuffix...)
		return out
	}
	combined := make([]string, 0, len(prevPrefix)+len(newSuffix))
	combined = append(combined, prevPrefix...)
	combined = append(combined, newSuffix...)
	var tr orcaFenceTracker
	for i := 0; i < len(prevPrefix); i++ {
		tr.step(combined, i, false)
	}
	if !tr.open {
		return combined
	}
	ch, n := tr.ch, tr.n
	closer := strings.Repeat(string(ch), n)
	// Check if newSuffix already closes the outer fence before any hard turn boundary;
	// remember the earliest soft boundary (e.g. `• ` / `> `) only in case the fence is never closed
	// (such as live TUI frames that omit closing ```), so markdown quotes/bullets inside a properly
	// closed ```markdown block are never prematurely split.
	closeBeforeBoundary := false
	firstSoftBoundary := -1
	insertAt := len(newSuffix)
	for idx, ln := range newSuffix {
		tr.step(combined, len(prevPrefix)+idx, false)
		if !tr.open {
			closeBeforeBoundary = true
			break
		}
		plain := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(ln, ""))
		if isOrcaFullWidthRuleLine(plain) || strings.HasPrefix(plain, "❯ ") || strings.HasPrefix(plain, "> 任务：") {
			if firstSoftBoundary >= 0 {
				insertAt = firstSoftBoundary
			} else {
				insertAt = idx
			}
			break
		}
		if firstSoftBoundary < 0 && isOrcaNonCodeTurnBoundary(ln) {
			firstSoftBoundary = idx
		}
	}
	if closeBeforeBoundary {
		return combined
	}
	if firstSoftBoundary >= 0 && firstSoftBoundary < insertAt {
		insertAt = firstSoftBoundary
	}
	// Trim any trailing blank lines before closing fence
	for insertAt > 0 && strings.TrimSpace(newSuffix[insertAt-1]) == "" {
		insertAt--
	}
	out := make([]string, 0, len(prevPrefix)+len(newSuffix)+1)
	out = append(out, prevPrefix...)
	out = append(out, newSuffix[:insertAt]...)
	out = append(out, closer)
	out = append(out, newSuffix[insertAt:]...)
	return out
}

// orcaScreensShareOverlap checks whether two consecutive `--screen` frames still overlap in their
// main body (meaning normal streaming/spinner updates or in-place table re-wrapping without a >1-viewport scroll jump).
func orcaScreensShareOverlap(prevScreen, curScreen string) bool {
	if strings.TrimSpace(prevScreen) == "" || strings.TrimSpace(curScreen) == "" {
		return true
	}
	prevMain, _ := splitOrcaScreenFooter(strings.Split(prevScreen, "\n"))
	curMain, _ := splitOrcaScreenFooter(strings.Split(curScreen, "\n"))
	if len(prevMain) == 0 || len(curMain) == 0 {
		return true
	}
	prevSet := make(map[string]bool, len(prevMain))
	prevTableCol0 := make(map[string]bool)
	for _, ln := range prevMain {
		if norm := normalizeOrcaAnchorLine(ln); len([]rune(norm)) >= 8 {
			prevSet[norm] = true
		}
		if cells, ok := parseOrcaBoxTableCells(ln); ok && len([]rune(cells[0])) >= 4 {
			prevTableCol0[cells[0]] = true
		}
	}
	for _, ln := range curMain {
		if norm := normalizeOrcaAnchorLine(ln); len([]rune(norm)) >= 8 && prevSet[norm] {
			return true
		}
		if cells, ok := parseOrcaBoxTableCells(ln); ok && len([]rune(cells[0])) >= 4 && prevTableCol0[cells[0]] {
			return true
		}
	}
	return false
}

// MergeOrcaScreenHistory stitches a newly rendered viewport frame onto accumulated scrollback history,
// preserving all scrolled-off earlier lines without duplicating bottom status/footer chrome.
func MergeOrcaScreenHistory(prevFull, newScreen string) string {
	prevFull = strings.TrimSpace(prevFull)
	newScreen = strings.TrimSpace(newScreen)
	if newScreen == "" {
		return prevFull
	}
	if prevFull == "" || isOrcaTUIPickerScreen(newScreen) || isOrcaTUIPickerScreen(prevFull) {
		return newScreen
	}
	if prevFull == newScreen {
		return prevFull
	}
	if strings.HasPrefix(newScreen, prevFull) {
		return CleanOrcaStartupPreamble(newScreen)
	}
	if strings.HasPrefix(prevFull, newScreen) {
		return CleanOrcaStartupPreamble(prevFull)
	}
	prevLines := strings.Split(prevFull, "\n")
	newLines := strings.Split(newScreen, "\n")
	prevMain, prevFooter := splitOrcaScreenFooter(prevLines)
	newMain, newFooter := splitOrcaScreenFooter(newLines)
	prevMain = stripOrcaTransientStreamingLines(prevMain)
	newMain = stripOrcaTransientStreamingLines(newMain)
	if len(prevMain) == 0 {
		return newScreen
	}
	// If newMain itself starts with the CLI boot banner, nothing has scrolled off the top of the session:
	// replace any partial startup-redraw prevMain directly instead of stacking duplicate boot logos!
	if linesStartWithCLIBanner(newMain) && !orcaLinesHaveSubstantialBodyBeforeBanner(prevMain, newMain) {
		mergedMain := collapseOrcaSubagentFooterDuplicates(collapseOrcaStartupBannerDuplicates(collapseOrcaBlinkingToolLineDuplicates(collapseOrcaLiveChecklistDuplicates(newMain))))
		combined := make([]string, 0, len(mergedMain)+len(newFooter)+1)
		combined = append(combined, mergedMain...)
		if len(newFooter) > 0 {
			combined = append(combined, newFooter...)
		}
		return formatOrcaScreen(combined)
	}
	if len(newMain) == 0 {
		footer := newFooter
		if len(footer) == 0 {
			footer = prevFooter
		}
		combined := make([]string, 0, len(prevMain)+len(footer))
		combined = append(combined, prevMain...)
		combined = append(combined, footer...)
		return formatOrcaScreen(combined)
	}

	// Scroll-viewport guard: `orca terminal read --screen` returns whichever 35-50 lines are currently
	// scrolled into Orca Desktop's viewport. If the user scrolled UP in Orca to inspect earlier output,
	// newMain matches an earlier slice of prevMain with substantial newer output still below it.
	// NEVER truncate prevMain below the scrolled region, and NEVER duplicate the old slice at the bottom!
	if isScrolledUpOrcaViewport(prevMain, newMain) {
		footer := newFooter
		if len(footer) == 0 {
			footer = prevFooter
		}
		combined := make([]string, 0, len(prevMain)+len(footer))
		combined = append(combined, prevMain...)
		if len(footer) > 0 {
			combined = append(combined, footer...)
		}
		return formatOrcaScreen(combined)
	}

	var mergedMain []string
	matched := false
	// Pass 0.5: When prevMain holds a richer Markdown table (from transcript SSOT) and newMain is a
	// wrapped PTY Unicode box-drawing viewport of that same turn, align via normalized cell-aware
	// matching FIRST so Pass 1's single-line tail anchor never overwrites the Markdown table with a
	// broken wrapped PTY table or duplicates it!
	hasPrevMdTable := false
	for i := max(0, len(prevMain)-120); i < len(prevMain); i++ {
		tr := strings.TrimSpace(prevMain[i])
		if strings.HasPrefix(tr, "|") && strings.HasSuffix(tr, "|") && strings.Contains(tr, "---") {
			hasPrevMdTable = true
			break
		}
	}
	if hasPrevMdTable {
		hasNewBoxTable := false
		for _, ln := range newMain {
			if strings.ContainsAny(ln, "│┌├└┬┼┴") {
				hasNewBoxTable = true
				break
			}
		}
		if hasNewBoxTable {
			if stitched, ok := alignNormalizedTranscriptAndLiveMain(prevMain, newMain); ok {
				mergedMain = stitched
				matched = true
			}
		}
	}
	// Bound backward search to the plausible incremental tail window so common lines from earlier turns
	// never false-match and silently wipe thousands of preserved scrollback lines!
	minP := max(0, len(prevMain)-len(newMain)-220)
	// Pass 1: try multiple meaningful anchor lines across the top of newMain and verify >=2 neighbor lines (or long anchor >=12 runes).
	maxAnchorScan := min(12, len(newMain))
	for anchorNewIdx := 0; anchorNewIdx < maxAnchorScan && !matched; anchorNewIdx++ {
		if !isMeaningfulAnchorLine(newMain[anchorNewIdx]) {
			continue
		}
		anchor := normalizeOrcaAnchorLine(newMain[anchorNewIdx])
		longAnchor := len([]rune(anchor)) >= 12
		for p := len(prevMain) - 1; p >= minP; p-- {
			if normalizeOrcaAnchorLine(prevMain[p]) != anchor {
				continue
			}
			ok := true
			checks := 0
			for d := 1; d <= 4 && anchorNewIdx+d < len(newMain) && p+d < len(prevMain); d++ {
				a := normalizeOrcaAnchorLine(newMain[anchorNewIdx+d])
				b := normalizeOrcaAnchorLine(prevMain[p+d])
				if a == "" && b == "" {
					continue
				}
				checks++
				if a != b {
					ok = false
					break
				}
				if checks >= 2 {
					break
				}
			}
			if ok && (checks >= 2 || (checks >= 1 && longAnchor) || p == len(prevMain)-1 || len(newMain)-anchorNewIdx <= 1) {
				prefixEnd := p - anchorNewIdx
				if prefixEnd < 0 {
					prefixEnd = 0
				}
				// Refuse to chop off >12 lines of already-accumulated newer output when newMain is scrolled up,
				// EXCEPT when newMain ends with genuinely fresh live lines (e.g. after a TUI collapses old tool calls into `… N more actions …`).
				if prefixEnd+len(newMain)+12 < len(prevMain) && !orcaNewMainHasFreshTail(prevMain, newMain) {
					mergedMain = prevMain
					matched = true
					break
				}
				mergedMain = spliceOrcaMainSafe(prevMain[:prefixEnd], newMain)
				matched = true
				break
			}
		}
	}
	// Pass 1.5: Table-row anchor alignment when a live CLI table widens its column widths or re-wraps cells
	// mid-stream (so exact line comparison in Pass 1 misses because later columns wrapped onto adjacent lines).
	if !matched {
		maxTblScan := min(16, len(newMain))
		for anchorNewIdx := 0; anchorNewIdx < maxTblScan && !matched; anchorNewIdx++ {
			newCells, ok := parseOrcaBoxTableCells(newMain[anchorNewIdx])
			if !ok || len([]rune(newCells[0])) < 4 {
				continue
			}
			col0 := newCells[0]
			for p := len(prevMain) - 1; p >= minP; p-- {
				prevCells, pOK := parseOrcaBoxTableCells(prevMain[p])
				if !pOK || prevCells[0] != col0 {
					continue
				}
				// Verify genuine table match via either a second matching col0 row below, a strong col1 prefix
				// match (>=4 runes), or a distinctive long col0 (>=8 runes) near the tail of prevMain.
				verified := false
				if len(newCells) >= 2 && len(prevCells) >= 2 && newCells[1] != "" && prevCells[1] != "" {
					if commonPrefixRuneCount(newCells[1], prevCells[1]) >= 4 {
						verified = true
					}
				}
				if !verified {
					prevLaterCol0 := map[string]bool{}
					for q := p + 1; q < len(prevMain); q++ {
						if pc, ok2 := parseOrcaBoxTableCells(prevMain[q]); ok2 && len([]rune(pc[0])) >= 4 {
							prevLaterCol0[pc[0]] = true
						}
					}
					for k := anchorNewIdx + 1; k < len(newMain); k++ {
						if nc, ok2 := parseOrcaBoxTableCells(newMain[k]); ok2 && nc[0] != col0 && prevLaterCol0[nc[0]] {
							verified = true
							break
						}
					}
				}
				if !verified && len([]rune(col0)) >= 8 && len(prevMain)-p <= 60 {
					verified = true
				}
				if !verified {
					continue
				}
				prefixEnd := p - anchorNewIdx
				if prefixEnd < 0 {
					prefixEnd = 0
				}
				// If newMain starts with a table header separator (`───┼───`) right above the matched row and
				// prevMain had a blank line right above `p`, preserve the header row above `p-1` cleanly!
				if anchorNewIdx == 1 && isOrcaTableSepLine(newMain[0]) && p >= 1 && strings.TrimSpace(prevMain[p-1]) == "" {
					prefixEnd = p - 1
				}
				if prefixEnd+len(newMain)+12 < len(prevMain) && !orcaNewMainHasFreshTail(prevMain, newMain) {
					mergedMain = prevMain
					matched = true
					break
				}
				mergedMain = spliceOrcaMainSafe(prevMain[:prefixEnd], newMain)
				matched = true
				break
			}
		}
	}
	// Pass 2: if no top line matched, match the first user prompt line (`> ...`) within the bounded tail window
	// (precompute ANSI-stripped lines once to avoid O(N*M) regex churn!).
	if !matched {
		plainLine := func(s string) string {
			if strings.IndexByte(s, 0x1b) < 0 {
				return strings.TrimSpace(s)
			}
			return strings.TrimSpace(orcaAnsiRe.ReplaceAllString(s, ""))
		}
		prevPlain := make([]string, len(prevMain)-minP)
		for p := minP; p < len(prevMain); p++ {
			prevPlain[p-minP] = plainLine(prevMain[p])
		}
		maxI := min(len(newMain), 20)
		newPlain := make([]string, maxI+1)
		for i := 0; i < min(len(newMain), maxI+1); i++ {
			newPlain[i] = plainLine(newMain[i])
		}
		for i := 0; i < maxI; i++ {
			tr := newPlain[i]
			if (!strings.HasPrefix(tr, "> ") && !strings.HasPrefix(tr, "❯ ")) || len([]rune(tr)) < 3 {
				continue
			}
			for p := len(prevMain) - 1; p >= minP; p-- {
				if prevPlain[p-minP] != tr {
					continue
				}
				neighborOK := len([]rune(tr)) >= 10 || p == len(prevMain)-1 || i == len(newMain)-1
				if !neighborOK && p+1 < len(prevMain) && i+1 < len(newMain) {
					if prevPlain[p+1-minP] == newPlain[i+1] || normalizeOrcaAnchorLine(prevMain[p+1]) == normalizeOrcaAnchorLine(newMain[i+1]) {
						neighborOK = true
					}
				}
				if !neighborOK && p > 0 && i > 0 {
					// Check previous non-blank line right above both prompts
					pp, ii := p-1, i-1
					for pp >= minP && prevPlain[pp-minP] == "" {
						pp--
					}
					for ii >= 0 && newPlain[ii] == "" {
						ii--
					}
					if pp >= minP && ii >= 0 && normalizeOrcaAnchorLine(prevMain[pp]) == normalizeOrcaAnchorLine(newMain[ii]) {
						neighborOK = true
					}
				}
				if !neighborOK && len(prevMain)-p <= 20 {
					// Short prompt near the live tail followed ONLY by blanks/spinners/blinking tool lines (no real reply & no newer prompt):
					// always align in place so 2s thinking/spinner redraw ticks NEVER duplicate `> 可以，补上。`!
					tailTransient := true
					for q := p + 1; q < len(prevMain); q++ {
						qt := prevPlain[q-minP]
						if qt == "" || isOrcaBrailleSpinnerLine(qt) || isOrcaWrappedSpinnerCont(qt) {
							continue
						}
						if _, _, isB := normalizeOrcaBlinkingLineKey(prevMain[q]); isB {
							continue
						}
						tailTransient = false
						break
					}
					if tailTransient {
						neighborOK = true
					}
				}
				if !neighborOK {
					continue
				}
				prefixEnd := p - i
				if prefixEnd < 0 {
					prefixEnd = 0
				}
				if prefixEnd+len(newMain)+12 < len(prevMain) && !orcaNewMainHasFreshTail(prevMain, newMain) {
					mergedMain = prevMain
					matched = true
					break
				}
				mergedMain = spliceOrcaMainSafe(prevMain[:prefixEnd], newMain)
				matched = true
				break
			}
			if matched {
				break
			}
		}
	}
	// Pass 2.5: Markdown-vs-TUI normalized alignment (when prevMain came from a Markdown transcript and
	// newMain is a rendered live TUI viewport with bullets/links/bold stripped): align cleanly without duplicating!
	if !matched {
		if stitched, ok := alignNormalizedTranscriptAndLiveMain(prevMain, newMain); ok {
			mergedMain = stitched
			matched = true
		}
	}
	if !matched {
		// Pass 3: mode-vote alignment on delta = prevIdx - newIdx across meaningful normalized lines in the tail window,
		// enforcing anti-truncation so a single repeated line can never chop or duplicate earlier history.
		tailStart := max(0, len(prevMain)-len(newMain)-220)
		tailPos := make(map[string][]int, len(prevMain)-tailStart)
		for idx := tailStart; idx < len(prevMain); idx++ {
			if !isMeaningfulAnchorLine(prevMain[idx]) {
				continue
			}
			if norm := normalizeOrcaAnchorLine(prevMain[idx]); len([]rune(norm)) >= 8 {
				tailPos[norm] = append(tailPos[norm], idx)
			}
		}
		deltaVotes := map[int]int{}
		for newIdx, ln := range newMain {
			if !isMeaningfulAnchorLine(ln) {
				continue
			}
			norm := normalizeOrcaAnchorLine(ln)
			if len([]rune(norm)) < 8 {
				continue
			}
			if positions, ok := tailPos[norm]; ok {
				// Pick the latest matching position for this line to favor tail alignment
				prevIdx := positions[len(positions)-1]
				d := prevIdx - newIdx
				deltaVotes[d]++
			}
		}
		bestDelta := 0
		bestVotes := 0
		for d, v := range deltaVotes {
			cluster := v + deltaVotes[d-1] + deltaVotes[d+1]
			if cluster > bestVotes {
				bestVotes = cluster
				bestDelta = d
			}
		}
		if bestVotes >= 3 {
			cut := max(0, bestDelta)
			if cut+len(newMain)+12 < len(prevMain) && !orcaNewMainHasFreshTail(prevMain, newMain) {
				mergedMain = prevMain
			} else {
				mergedMain = spliceOrcaMainSafe(prevMain[:cut], newMain)
			}
		} else if len(prevMain) >= 12 {
			// Before blind append, trim any normalized suffix-of-prevMain / prefix-of-newMain overlap (precomputing plain slices once -> O(maxOv) regex!).
			plainTrim := func(s string) string {
				if strings.IndexByte(s, 0x1b) < 0 {
					return strings.TrimSpace(s)
				}
				return strings.TrimSpace(orcaAnsiRe.ReplaceAllString(s, ""))
			}
			maxOv := min(len(prevMain), len(newMain))
			if maxOv > 120 {
				maxOv = 120
			}
			prevTailPlain := make([]string, maxOv)
			newHeadPlain := make([]string, maxOv)
			baseOff := len(prevMain) - maxOv
			for k := 0; k < maxOv; k++ {
				prevTailPlain[k] = plainTrim(prevMain[baseOff+k])
				newHeadPlain[k] = plainTrim(newMain[k])
			}
			ovFound := 0
			for ov := maxOv; ov >= 2; ov-- {
				eq := true
				nonBlank := 0
				pOff := maxOv - ov
				for k := 0; k < ov; k++ {
					a := prevTailPlain[pOff+k]
					if a != newHeadPlain[k] {
						eq = false
						break
					}
					if a != "" {
						nonBlank++
					}
				}
				if eq && nonBlank >= 2 {
					ovFound = ov
					break
				}
			}
			if ovFound > 0 {
				mergedMain = spliceOrcaMainSafe(prevMain[:len(prevMain)-ovFound], newMain)
			} else {
				mergedMain = spliceOrcaMainSafe(append(append([]string(nil), prevMain...), ""), newMain)
			}
		} else {
			mergedMain = newMain
		}
	}
	mergedMain = collapseOrcaSubagentFooterDuplicates(collapseOrcaStartupBannerDuplicates(collapseOrcaBlinkingToolLineDuplicates(collapseOrcaLiveChecklistDuplicates(mergedMain))))
	combined := make([]string, 0, len(mergedMain)+len(newFooter)+1)
	combined = append(combined, mergedMain...)
	if len(newFooter) > 0 {
		combined = append(combined, newFooter...)
	}
	return formatOrcaScreen(combined)
}

var (
	orcaAnsiRe         = regexp.MustCompile(`\x1b\[[0-9;:?<=>]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[P_^][^\x1b]*(?:\x1b\\|\x9c)|\x1b[()#][0-9A-Za-z]`)
	orcaPastedGlueRe   = regexp.MustCompile(`\[Pasted text #\d+\s+\+\d+\s+lines?\]\s*$`)
	orcaShellPromptRe  = regexp.MustCompile(`^(?:❯|PS\s+[A-Za-z]:\\[^>]*>|[A-Za-z]:\\[^>]*>|[$%]\s+)`)
	orcaBannerGlyphsRe = regexp.MustCompile(`[▄▀█▌▐░▒▓■□]{2,}`)
)

// isOrcaPixelLogoLine reports whether a terminal line contains CLI pixel-art logo blocks
// (including 2-char legs like `▄▀   ▀▄` or ANSI-colored blocks like rainbow Antigravity/Claude mascots).
func isOrcaPixelLogoLine(ln string) bool {
	plain := ln
	if strings.IndexByte(plain, 0x1b) >= 0 {
		plain = orcaAnsiRe.ReplaceAllString(plain, "")
	}
	plain = strings.TrimSpace(plain)
	if plain == "" {
		return false
	}
	blockCount := 0
	for _, r := range plain {
		if r >= 0x2580 && r <= 0x259F || r == '■' || r == '□' {
			blockCount++
		}
	}
	if blockCount < 2 {
		return false
	}
	// Pure pixel-art logo line with >=2 block runes and only whitespace otherwise (e.g. `▄▀   ▀▄`, `▀▀▀▀▀▀`).
	// Lines that combine a pixel mascot with real text (e.g. model header `▀▀▀▀▀▀▀▀  Gemini 4 Neon (High)`)
	// are classified by isOrcaBootSplashAnchorNoise instead of being treated as bare logo art.
	for _, r := range plain {
		if r == ' ' || r == '\t' || (r >= 0x2580 && r <= 0x259F) || r == '■' || r == '□' {
			continue
		}
		return false
	}
	return true
}

func isOrcaPromptPrefixLine(tr string) (string, bool) {
	for _, pfx := range []string{"> ", "❯ ", "› "} {
		if strings.HasPrefix(tr, pfx) {
			return strings.TrimSpace(strings.TrimPrefix(tr, pfx)), true
		}
	}
	return "", false
}

func compactOrcaPromptKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// isOrcaStandaloneSpinnerLine reports whether a trimmed line contains ONLY transient braille spinner dots (e.g. "⣯", "⠇").
func isOrcaStandaloneSpinnerLine(tr string) bool {
	if tr == "" {
		return false
	}
	count := 0
	for _, r := range tr {
		if r == ' ' || r == '\t' {
			continue
		}
		if r >= 0x2800 && r <= 0x28FF {
			count++
			continue
		}
		return false
	}
	return count > 0 && count <= 4
}

// collapsePSReadLineRedrawLine collapses ANSI-stripped PowerShell PSReadLine inline redraws where the same
// agent launch command (e.g. `agy '--dangerously-skip-permissions'`) gets concatenated 2-15x onto one line,
// optionally followed by gray history ghost text like `'--conversation' '<uuid>'`.
func collapsePSReadLineRedrawLine(line string) string {
	tr := strings.TrimSpace(line)
	if len(tr) < 40 || !orcaShellPromptRe.MatchString(tr) {
		return line
	}
	for _, bin := range []string{"agy", "claude", "codex", "opencode"} {
		low := strings.ToLower(tr)
		first := strings.Index(low, bin+" ")
		if first < 0 || first > 64 {
			continue
		}
		// Count repeated occurrences of `<bin> ` or `<bin> '--` on the same line
		rest := tr[first:]
		lowRest := low[first:]
		occ := strings.Count(lowRest, bin+" ")
		if occ < 2 {
			continue
		}
		// Extract the first single clean command chunk before the second repetition
		second := strings.Index(lowRest[len(bin)+1:], bin+" ")
		if second > 0 {
			chunk := strings.TrimSpace(rest[:len(bin)+1+second])
			if chunk != "" {
				prefix := strings.TrimSpace(tr[:first])
				if prefix != "" {
					return prefix + " " + chunk
				}
				return chunk
			}
		}
	}
	return line
}

func isOrcaShellPreambleLine(tr string) bool {
	low := strings.ToLower(tr)
	if strings.Contains(low, "oh-my-posh") ||
		strings.Contains(low, "ohmyposh.dev") ||
		low == "hey friend" ||
		strings.HasPrefix(low, "in an effort to grow oh-my-posh") ||
		strings.HasPrefix(low, "longer support the powershell module") ||
		strings.HasPrefix(low, "added benefit of the module disappeared") ||
		strings.HasPrefix(low, "maintaining it increased") ||
		strings.HasPrefix(low, "however, this doesn't mean oh-my-posh") ||
		strings.HasPrefix(low, "terminal, it just means that you'll have") ||
		strings.HasPrefix(low, "tool to install it") ||
		strings.HasPrefix(low, "all you need to do, is follow the migration guide") ||
		strings.HasPrefix(low, "powershell 7.") ||
		strings.HasPrefix(low, "windows powershell") ||
		strings.HasPrefix(low, "copyright (c) microsoft corporation") ||
		strings.HasPrefix(low, "loading personal and system profiles") {
		return true
	}
	return false
}

func isOrcaShellAgentLaunchLine(tr string) bool {
	if !orcaShellPromptRe.MatchString(tr) {
		return false
	}
	low := strings.ToLower(tr)
	for _, bin := range []string{"agy ", "agy.exe", "claude ", "claude.exe", "codex ", "codex.exe", "opencode ", "opencode.exe"} {
		if strings.Contains(low, bin) {
			return true
		}
	}
	return false
}

func isOrcaSignedInOrSessionLine(tr string) bool {
	if tr == "" {
		return false
	}
	if strings.HasPrefix(tr, "● ") || strings.HasPrefix(tr, "○ ") || strings.HasPrefix(tr, "▸ ") || strings.HasPrefix(tr, "✓ ") {
		return true
	}
	if strings.HasPrefix(tr, "> ") && !strings.HasPrefix(tr, "> 1. Google OAuth") && !strings.HasPrefix(tr, "> 2. Use a Google Cloud") {
		return true
	}
	low := strings.ToLower(tr)
	if (strings.Contains(low, "gemini ") || strings.Contains(low, "claude ") || strings.Contains(low, "gpt-") || strings.Contains(low, "@gmail.com") || strings.Contains(low, "google ai ultra")) &&
		!strings.Contains(low, "not signed in") {
		return true
	}
	return false
}

// cleanOrcaStartupPreambleLines trims transient PowerShell/oh-my-posh startup banners, PSReadLine
// repeated launch command redraws, standalone braille spinner frames, and brief pre-auth login flashes
// that accumulate in Orca's raw stream scrollback before the agent session settles.
func cleanOrcaStartupPreambleLines(lines []string) []string {
	if len(lines) == 0 {
		return lines
	}
	// Never strip the active bottom live footer dock (e.g. `─── / > / ─── / ? for shortcuts / Powerline`):
	// on 30-50 line viewport `--screen` frames, `len(lines) < 80`, so scanning the whole slice would falsely
	// delete the live `? for shortcuts` hint line!
	mainPart, footerPart := splitOrcaScreenFooter(lines)
	if len(mainPart) == 0 {
		return lines
	}
	scanLimit := min(len(mainPart), 80)
	hasStartupNoise := false
	for i := 0; i < scanLimit; i++ {
		tr := strings.TrimSpace(mainPart[i])
		if tr == "" {
			continue
		}
		if isOrcaShellPreambleLine(tr) ||
			isOrcaShellAgentLaunchLine(tr) ||
			isOrcaStandaloneSpinnerLine(tr) ||
			strings.Contains(tr, "You are currently not signed in.") ||
			strings.Contains(tr, "Select login method:") ||
			strings.Contains(tr, "? for shortcuts") ||
			(orcaBannerGlyphsRe.MatchString(tr) && strings.Contains(tr, "[Pasted text #")) {
			hasStartupNoise = true
			break
		}
	}
	if !hasStartupNoise {
		return lines
	}

	out := make([]string, len(mainPart))
	copy(out, mainPart)

	// Step 1: Drop pre-agent shell banner (e.g. oh-my-posh) + echoed shell launch command when agent output follows.
	launchIdx := -1
	preambleEnd := -1
	for i := 0; i < min(len(out), 45); i++ {
		tr := strings.TrimSpace(out[i])
		if tr == "" {
			continue
		}
		if isOrcaShellPreambleLine(tr) {
			preambleEnd = i
			continue
		}
		if isOrcaShellAgentLaunchLine(tr) {
			launchIdx = i
			break
		}
		// Stop looking once we're already inside real agent content
		if orcaBannerGlyphsRe.MatchString(tr) || isOrcaSignedInOrSessionLine(tr) {
			break
		}
	}
	if launchIdx >= 0 {
		hasAgentAfter := false
		for j := launchIdx + 1; j < min(len(out), launchIdx+45); j++ {
			tr := strings.TrimSpace(out[j])
			if tr != "" && !isOrcaStandaloneSpinnerLine(tr) {
				hasAgentAfter = true
				break
			}
		}
		if hasAgentAfter {
			out = out[launchIdx+1:]
		} else {
			out[launchIdx] = collapsePSReadLineRedrawLine(out[launchIdx])
			if preambleEnd >= 0 && preambleEnd < launchIdx {
				out = out[launchIdx:]
			}
		}
	} else if preambleEnd >= 0 {
		hasAfter := false
		for j := preambleEnd + 1; j < min(len(out), preambleEnd+30); j++ {
			if strings.TrimSpace(out[j]) != "" {
				hasAfter = true
				break
			}
		}
		if hasAfter {
			out = out[preambleEnd+1:]
		}
	}

	// Step 2: Drop brief unauthenticated boot flash ("You are currently not signed in." / "Select login method:")
	// whenever the real signed-in banner or conversation follows immediately after.
	// Abort scanning as soon as real conversation content (`> ` prompt or `● ` tool call) appears!
	notSignedIdx := -1
	for i := 0; i < min(len(out), 50); i++ {
		tr := strings.TrimSpace(out[i])
		if (strings.HasPrefix(tr, "> ") && !strings.HasPrefix(tr, "> 1.") && !strings.HasPrefix(tr, "> 2.")) || strings.HasPrefix(tr, "● ") {
			break
		}
		if strings.Contains(tr, "You are currently not signed in.") || strings.HasPrefix(tr, "Select login method:") {
			notSignedIdx = i
			break
		}
	}
	if notSignedIdx >= 0 {
		signedInIdx := -1
		for j := notSignedIdx + 1; j < min(len(out), notSignedIdx+55); j++ {
			tr := strings.TrimSpace(out[j])
			if isOrcaSignedInOrSessionLine(tr) {
				signedInIdx = j
				break
			}
		}
		if signedInIdx > notSignedIdx {
			// Include the logo top row right above the signed-in banner if present
			keepFrom := signedInIdx
			if keepFrom > notSignedIdx+1 && orcaBannerGlyphsRe.MatchString(strings.TrimSpace(out[keepFrom-1])) {
				keepFrom--
			}
			out = out[keepFrom:]
		}
	}

	// Step 3: Clean remaining startup-window noise (standalone braille spinners, glued [Pasted text], stray ? for shortcuts)
	cleaned := make([]string, 0, len(out)+len(footerPart))
	headLimit := min(len(out), 80)
	for i, ln := range out {
		if i < headLimit {
			tr := strings.TrimSpace(ln)
			if isOrcaStandaloneSpinnerLine(tr) {
				continue
			}
			if strings.HasPrefix(strings.ToLower(tr), "? for shortcuts") {
				continue
			}
			if isOrcaShellAgentLaunchLine(tr) {
				ln = collapsePSReadLineRedrawLine(ln)
			}
			if orcaBannerGlyphsRe.MatchString(ln) && strings.Contains(ln, "[Pasted text #") {
				ln = strings.TrimRight(orcaPastedGlueRe.ReplaceAllString(ln, ""), " \t")
				// Avoid duplicating the exact same banner row right above it
				if len(cleaned) > 0 && strings.TrimSpace(cleaned[len(cleaned)-1]) == strings.TrimSpace(ln) {
					continue
				}
				if len(cleaned) > 1 && strings.TrimSpace(cleaned[len(cleaned)-1]) == "" && strings.TrimSpace(cleaned[len(cleaned)-2]) == strings.TrimSpace(ln) {
					continue
				}
			}
		}
		if strings.TrimSpace(ln) == "" {
			if len(cleaned) == 0 || cleaned[len(cleaned)-1] == "" {
				continue
			}
		}
		cleaned = append(cleaned, ln)
	}
	cleaned = collapseOrcaStartupBannerDuplicates(cleaned)
	if len(footerPart) > 0 {
		cleaned = append(cleaned, footerPart...)
	}
	return cleaned
}

func isOrcaCLIBannerHeaderLine(ln string) bool {
	low := strings.ToLower(stripOrcaSpinnerPrefix(ln))
	if low == "" || len([]rune(low)) > 120 {
		return false
	}
	for _, sig := range []string{
		"antigravity cli ", "claude code", "openai codex", "codex cli", "cursor agent", "welcome to claude",
	} {
		if strings.Contains(low, sig) {
			return true
		}
	}
	return false
}

func linesStartWithCLIBanner(lines []string) bool {
	seen := 0
	for _, ln := range lines {
		tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(ln, ""))
		if tr == "" {
			continue
		}
		if isOrcaCLIBannerHeaderLine(tr) || isOrcaPixelLogoLine(tr) {
			return true
		}
		seen++
		if seen >= 8 {
			break
		}
	}
	return false
}

func isOrcaAssistantOutputLine(ln string) bool {
	tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(ln, ""))
	if tr == "" || isOrcaCLIBannerHeaderLine(tr) || isOrcaPixelLogoLine(tr) {
		return false
	}
	if strings.HasPrefix(tr, "● ") || strings.HasPrefix(tr, "○ Thought") || strings.HasPrefix(tr, "▸ Thought") ||
		strings.HasPrefix(tr, "▾ Thought") || strings.HasPrefix(tr, "✓ ") || strings.HasPrefix(tr, "✔ ") ||
		strings.HasPrefix(tr, "```") || strings.Contains(tr, "Thought for ") {
		return true
	}
	return false
}

func orcaLinesHaveSubstantialBodyBeforeBanner(prevMain, newMain []string) bool {
	if len(prevMain) <= len(newMain)+16 {
		return false
	}
	promptCnt := 0
	assistCnt := 0
	for _, ln := range prevMain {
		tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(ln, ""))
		if strings.HasPrefix(tr, "> ") && len([]rune(tr)) >= 4 && !isLikelyTerminalHandshakeLeak(tr) {
			promptCnt++
		}
		if isOrcaAssistantOutputLine(tr) {
			assistCnt++
		}
	}
	return promptCnt >= 2 && assistCnt >= 2
}

// collapseOrcaStartupBannerDuplicates removes repeated startup logo/banner redraws and progressive
// partial prompt echoes (e.g. `> ]750` -> `> ]7501;...` -> full `> 任务：《...》`) that occur before
// the first real assistant output when ConPTY/TUI redraws the boot screen multiple times.
func collapseOrcaStartupBannerDuplicates(lines []string) []string {
	if len(lines) < 3 {
		return lines
	}
	// Step 0: Strip historical interactive /resume & slash-command autocomplete picker dumps that precede
	// the real conversation in raw PTY scrollback (e.g. manually opening Orca, typing `/resu` -> `Conversations`
	// -> `Search: ...` -> selecting a conversation to resume).
	lines = stripBuriedInteractivePickerPreamble(lines)
	if len(lines) < 3 {
		return lines
	}
	startupEnd := min(len(lines), 90)
	for i := 0; i < startupEnd; i++ {
		if isOrcaAssistantOutputLine(lines[i]) {
			startupEnd = i
			break
		}
	}
	if startupEnd < 2 {
		return lines
	}

	// Step 1: If the CLI boot banner header appears multiple times before any assistant output,
	// drop all partial boot frames before the LAST complete boot banner.
	lastBannerIdx := -1
	bannerCount := 0
	for i := 0; i < startupEnd; i++ {
		if isOrcaCLIBannerHeaderLine(lines[i]) {
			bannerCount++
			lastBannerIdx = i
		}
	}
	if bannerCount >= 2 && lastBannerIdx > 0 {
		keepFrom := lastBannerIdx
		for keepFrom > 0 && keepFrom > lastBannerIdx-3 {
			prevTr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(lines[keepFrom-1], ""))
			if prevTr != "" && orcaBannerGlyphsRe.MatchString(prevTr) && !isOrcaCLIBannerHeaderLine(prevTr) {
				keepFrom--
			} else {
				break
			}
		}
		if keepFrom > 0 {
			lines = lines[keepFrom:]
			startupEnd -= keepFrom
		}
	}

	// Step 2: Within the remaining pre-assistant startup zone, collapse repeated / progressively-grown
	// user prompt blocks (`> ...` / `❯ ...` / `› ...`) keeping only the final most complete prompt block.
	type promptSpan struct {
		start int
		end   int
		body  string
	}
	var spans []promptSpan
	for i := 0; i < startupEnd; i++ {
		tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(lines[i], ""))
		firstBody, isPrompt := isOrcaPromptPrefixLine(tr)
		if !isPrompt {
			continue
		}
		j := i + 1
		parts := []string{firstBody}
		for j < startupEnd {
			ntr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(lines[j], ""))
			_, nextIsPrompt := isOrcaPromptPrefixLine(ntr)
			if ntr == "" || nextIsPrompt || isOrcaFullWidthRuleLine(ntr) ||
				isOrcaCLIBannerHeaderLine(ntr) || isOrcaPixelLogoLine(ntr) || isOrcaFooterOrChrome(ntr) {
				break
			}
			parts = append(parts, ntr)
			j++
		}
		spans = append(spans, promptSpan{start: i, end: j, body: strings.TrimSpace(strings.Join(parts, " "))})
		i = j - 1
	}
	if len(spans) >= 2 {
		last := spans[len(spans)-1]
		lastCompact := compactOrcaPromptKey(last.body)
		dropRange := make([]bool, len(lines))
		droppedAny := false
		for k := 0; k < len(spans)-1; k++ {
			prevBody := spans[k].body
			prevCompact := compactOrcaPromptKey(prevBody)
			sameOrPrefix := prevBody == last.body ||
				(prevCompact != "" && prevCompact == lastCompact) ||
				(len(prevBody) >= 3 && strings.HasPrefix(last.body, prevBody)) ||
				(len([]rune(prevCompact)) >= 4 && strings.HasPrefix(lastCompact, prevCompact)) ||
				isLikelyTerminalHandshakeLeak(prevBody)
			if !sameOrPrefix {
				pr := []rune(prevCompact)
				lr := []rune(lastCompact)
				if len(pr) >= 10 && len(lr) >= 10 && string(pr[:10]) == string(lr[:10]) {
					sameOrPrefix = true
				}
			}
			if sameOrPrefix {
				clearUntil := spans[k+1].start
				for idx := spans[k].start; idx < clearUntil; idx++ {
					dropRange[idx] = true
				}
				droppedAny = true
			}
		}
		if droppedAny {
			out := make([]string, 0, len(lines))
			for idx, ln := range lines {
				if dropRange[idx] {
					continue
				}
				if strings.TrimSpace(ln) == "" && (len(out) == 0 || strings.TrimSpace(out[len(out)-1]) == "") {
					continue
				}
				out = append(out, ln)
			}
			return out
		}
	}

	// Step 3: If an orphaned/broken partial pixel-logo fragment (without a full CLI header line) sits
	// above the first prompt in the startup zone, strip the broken fragment cleanly so half-rendered
	// rainbow logos never flash before Turn 1.
	if bannerCount == 0 && len(spans) >= 1 && spans[0].start > 0 {
		hasOrphanLogo := false
		allSplashOrBlank := true
		for idx := 0; idx < spans[0].start; idx++ {
			tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(lines[idx], ""))
			if tr == "" || isOrcaFullWidthRuleLine(tr) || isOrcaFooterOrChrome(tr) {
				continue
			}
			if isOrcaPixelLogoLine(tr) {
				hasOrphanLogo = true
				continue
			}
			// Only treat broken partial logo + email/path chrome as orphan splash; preserve real model headers (e.g. "Gemini 4 Neon (High)").
			strippedLogo := strings.TrimSpace(strings.TrimLeftFunc(strings.ToLower(tr), func(r rune) bool {
				return r == ' ' || r == '\t' || (r >= 0x2580 && r <= 0x259F) || r == '■' || r == '□'
			}))
			if strippedLogo == "" || orcaAnchorEmailRe.MatchString(strippedLogo) || orcaAnchorDrivePathRe.MatchString(strippedLogo) {
				if strings.ContainsAny(tr, "▄▀█▌▐■□") {
					hasOrphanLogo = true
				}
				continue
			}
			allSplashOrBlank = false
			break
		}
		if hasOrphanLogo && allSplashOrBlank {
			return lines[spans[0].start:]
		}
	}
	return lines
}

var (
	orcaExitResumeHeaderRe = regexp.MustCompile(`(?i)^(?:resume with\b.*:?|resume this session with:?|to (?:continue|resume) this session,?\s*run:?)$`)
	orcaExitResumeCmdRe    = regexp.MustCompile(`(?i)^(?:agy|claude|codex|cursor-agent)\s+(?:resume\s+|(?:--conversation|--resume|-r)(?:\s+|=))["']?[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}["']?(?:\s+.*)?$`)
	orcaExitShellPromptRe = regexp.MustCompile(`(?i)^(?:PS\s+[A-Z]:\\.*>|\[?Process exited.*\]?|[A-Z]:\\[^>]*>|.*@.*[:~].*[$#%]\s*|[\$%#❯➜]\s*|╰─[❯➜\$%]\s*)$`)
)

func stripBuriedInteractivePickerPreamble(lines []string) []string {
	if len(lines) < 4 {
		return lines
	}
	isPickerSignal := func(tr string) bool {
		low := strings.ToLower(tr)
		if tr == "Conversations" || strings.HasPrefix(tr, "Conversations (") {
			return true
		}
		if strings.Contains(tr, "↑/↓ Navigate") && (strings.Contains(tr, "enter Select") || strings.Contains(tr, "←/→ Page")) {
			return true
		}
		if strings.HasPrefix(tr, "Search:") {
			return true
		}
		if strings.HasPrefix(low, "/add-dir") && strings.Contains(low, "workspace") {
			return true
		}
		if strings.HasPrefix(low, "/resume") && strings.Contains(low, "past conversations") {
			return true
		}
		if strings.HasPrefix(low, "sume ") && strings.Contains(low, "past conversations") {
			return true
		}
		return false
	}
	isPickerMenuLine := func(tr string) bool {
		if tr == "" || isOrcaFullWidthRuleLine(tr) || isOrcaFooterOrChrome(tr) || isPickerSignal(tr) {
			return true
		}
		if strings.HasPrefix(tr, "↓ ") && strings.HasSuffix(tr, " more") {
			return true
		}
		// Partial slash command prompt while typing `/`, `/resu`, etc.
		if body, ok := isOrcaPromptPrefixLine(tr); ok {
			b := strings.TrimSpace(body)
			if b == "/" || (strings.HasPrefix(b, "/") && len(b) <= 12 && !strings.Contains(b, " ")) {
				return true
			}
			// Selected row inside Conversations picker (`> Title   1350 steps  just now`)
			if strings.Contains(b, " steps") && (strings.Contains(b, " ago") || strings.Contains(b, "just") || strings.Contains(b, "now")) {
				return true
			}
		}
		if strings.Contains(tr, " steps") && (strings.Contains(tr, " ago") || strings.Contains(tr, "just now")) {
			return true
		}
		return false
	}

	lastPickerIdx := -1
	scanLimit := len(lines)
	if scanLimit > 160 {
		scanLimit = 160
	}
	for i := 0; i < scanLimit; i++ {
		if isOrcaAssistantOutputLine(lines[i]) {
			break
		}
		tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(lines[i], ""))
		if isPickerSignal(tr) {
			lastPickerIdx = i
		}
	}
	if lastPickerIdx < 0 {
		return lines
	}
	// Advance past the rest of the picker list until the first real conversation line (assistant turn or real user prompt).
	cut := lastPickerIdx + 1
	for cut < len(lines) {
		if isOrcaAssistantOutputLine(lines[cut]) {
			break
		}
		tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(lines[cut], ""))
		if isPickerMenuLine(tr) {
			cut++
			continue
		}
		// Walk past unselected Conversations picker rows if a real assistant/user prompt exists right below.
		if cut-lastPickerIdx <= 25 {
			hasRealBelow := false
			for k := cut + 1; k < len(lines) && k <= cut+30; k++ {
				if isOrcaAssistantOutputLine(lines[k]) {
					hasRealBelow = true
					break
				}
				ktr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(lines[k], ""))
				if body, ok := isOrcaPromptPrefixLine(ktr); ok && !isPickerMenuLine(ktr) && len(strings.TrimSpace(body)) >= 4 {
					hasRealBelow = true
					break
				}
			}
			if hasRealBelow && !strings.HasPrefix(tr, "> ") && !strings.HasPrefix(tr, "❯ ") && !strings.HasPrefix(tr, "› ") {
				cut++
				continue
			}
		}
		break
	}
	if cut > 0 && cut < len(lines) {
		return lines[cut:]
	}
	return lines
}

func isOrcaPostExitShellPromptLine(tr string) bool {
	tr = strings.TrimSpace(tr)
	if tr == "" {
		return true
	}
	if orcaExitShellPromptRe.MatchString(tr) {
		return true
	}
	// Oh-my-posh / Starship / Powerline shell prompt lines (e.g. `27083@FENGZX  D:\mywork  [07:12]`):
	// never confuse them with CLI status pills (`剩余 │`, `重置:`, `💾`, `🤖`).
	if strings.ContainsAny(tr, "\ue0b0\ue0b2") && !isOrcaActiveDockFooterLine(tr) &&
		!strings.Contains(tr, "🤖") && !strings.Contains(tr, "💾") && !strings.Contains(tr, "⏳") && !strings.Contains(tr, "📅") {
		return true
	}
	return false
}

func isOrcaActiveDockFooterLine(tr string) bool {
	low := strings.ToLower(strings.TrimSpace(tr))
	if low == "" {
		return false
	}
	return strings.Contains(low, "? for shortcuts") ||
		strings.Contains(low, "esc to cancel") ||
		strings.Contains(low, "esc to interrupt") ||
		strings.Contains(low, "shift+tab") ||
		strings.Contains(low, "context left") ||
		strings.Contains(low, "剩余 │") ||
		strings.Contains(low, "remaining")
}

// extractOrcaExitedResumeCommand inspects the trailing lines of an Orca terminal screen to detect whether
// the underlying AI CLI (agy / claude / codex / cursor-agent) has exited and printed a resume command
// (e.g. `Resume with -c (or command below):\nagy --conversation=40a15319-...`), returning the normalized
// resume command and true when exited. Never triggers while an active TUI dock or streaming output is visible.
func extractOrcaExitedResumeCommand(lines []string) (string, bool) {
	if len(lines) == 0 {
		return "", false
	}
	start := 0
	if len(lines) > 20 {
		start = len(lines) - 20
	}
	tail := lines[start:]
	// Note: historical completed milestones (`● Ran ...`, `● Edited ...`, `▸ Thought for ...`) remain visible
	// above the exit notice after `/exit`, so do NOT call orcaScreenShowsActiveWork(tail) here; instead rely
	// on the strict bottom-of-screen check (no active TUI dock footer, last non-shell line is the exact resume
	// command, and explicit CLI exit header or trailing shell prompt is present).
	// Strip trailing blank lines and trailing post-exit shell prompt / process-exit lines.
	end := len(tail)
	for end > 0 {
		tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(tail[end-1], ""))
		if isOrcaPostExitShellPromptLine(tr) {
			end--
			continue
		}
		break
	}
	if end == 0 {
		return "", false
	}
	// If an active CLI TUI footer dock is still sitting at the bottom, the CLI is alive (NOT exited!).
	for i := end - 1; i >= max(0, end-4); i-- {
		tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(tail[i], ""))
		if isOrcaActiveDockFooterLine(tr) {
			return "", false
		}
	}
	lastTr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(tail[end-1], ""))
	if !orcaExitResumeCmdRe.MatchString(lastTr) {
		return "", false
	}
	// Guard against markdown code fences in normal assistant replies.
	if strings.HasPrefix(lastTr, "`") {
		return "", false
	}
	// Check whether an official CLI exit-resume header sits immediately above (within 1 blank line).
	headerFound := false
	for i := end - 2; i >= max(0, end-4); i-- {
		tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(tail[i], ""))
		if tr == "" {
			continue
		}
		if orcaExitResumeHeaderRe.MatchString(tr) {
			headerFound = true
		}
		break
	}
	// Require either an explicit exit header (`Resume with -c ...:` / `Resume this session with:` / `To continue this session, run`)
	// OR a trailing shell prompt / process-exit line after the bare resume command so normal prose never false-triggers.
	hasTrailingShell := end < len(tail) && func() bool {
		for i := end; i < len(tail); i++ {
			tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(tail[i], ""))
			if tr != "" && isOrcaPostExitShellPromptLine(tr) {
				return true
			}
		}
		return false
	}()
	if !headerFound && !hasTrailingShell {
		return "", false
	}
	return normalizeOrcaResumeCommand(lastTr), true
}

// ExtractOrcaExitedResumeCommand is the exported string wrapper around extractOrcaExitedResumeCommand.
func ExtractOrcaExitedResumeCommand(screen string) (string, bool) {
	if strings.TrimSpace(screen) == "" {
		return "", false
	}
	return extractOrcaExitedResumeCommand(strings.Split(screen, "\n"))
}

// ExtractOrcaScreenResumeCommand passively extracts an official CLI resume banner command
// (an explicit resume header line like `Resume with -c (or command below):` immediately followed
// by a bare `agy/claude/codex/cursor-agent` UUID resume command) from a saved or live terminal screen,
// even when an active TUI prompt or status dock still sits below it. Never implies the CLI has exited.
func ExtractOrcaScreenResumeCommand(screen string) string {
	if strings.TrimSpace(screen) == "" {
		return ""
	}
	lines := strings.Split(screen, "\n")
	start := 0
	if len(lines) > 120 {
		start = len(lines) - 120
	}
	tail := lines[start:]
	for i := len(tail) - 1; i >= 1; i-- {
		tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(tail[i], ""))
		if tr == "" || strings.HasPrefix(tr, "`") || !orcaExitResumeCmdRe.MatchString(tr) {
			continue
		}
		for j := i - 1; j >= max(0, i-2); j-- {
			hdr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(tail[j], ""))
			if hdr == "" {
				continue
			}
			if orcaExitResumeHeaderRe.MatchString(hdr) {
				if norm := normalizeOrcaResumeCommand(tr); norm != "" {
					return norm
				}
			}
			break
		}
	}
	return ""
}

// stripOrcaExitedResumeNoticeLines removes a trailing CLI exit-resume notice block
// (`Resume with -c (or command below):\nagy --conversation=...` + any trailing post-exit shell prompt)
// from the very end of a terminal screen while preserving normal conversation content above it.
func stripOrcaExitedResumeNoticeLines(lines []string) []string {
	if len(lines) == 0 {
		return lines
	}
	if _, exited := extractOrcaExitedResumeCommand(lines); !exited {
		return lines
	}
	end := len(lines)
	for end > 0 {
		tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(lines[end-1], ""))
		if isOrcaPostExitShellPromptLine(tr) {
			end--
			continue
		}
		break
	}
	if end > 0 && orcaExitResumeCmdRe.MatchString(strings.TrimSpace(orcaAnsiRe.ReplaceAllString(lines[end-1], ""))) {
		end--
	}
	for end > 0 {
		tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(lines[end-1], ""))
		if tr == "" {
			end--
			continue
		}
		if orcaExitResumeHeaderRe.MatchString(tr) {
			end--
			continue
		}
		break
	}
	for end > 0 && strings.TrimSpace(orcaAnsiRe.ReplaceAllString(lines[end-1], "")) == "" {
		end--
	}
	return lines[:end]
}

// hasDupStartupPromptInHead checks whether head (<=4KB) contains >=2 prompt lines (`> `, `❯ `, `› `,
// even when prefixed with ANSI color codes or indentation) or an orphaned partial pixel-art logo
// BEFORE the first assistant output line.
func hasDupStartupPromptInHead(head string) bool {
	if !strings.Contains(head, "> ") && !strings.Contains(head, "❯ ") && !strings.Contains(head, "› ") {
		return false
	}
	promptsBeforeAssist := 0
	sawPixelLogo := false
	sawBannerHeader := false
	s := head
	for len(s) > 0 {
		var ln string
		if nl := strings.IndexByte(s, '\n'); nl >= 0 {
			ln = s[:nl]
			s = s[nl+1:]
		} else {
			ln = s
			s = ""
		}
		tr := ln
		if strings.IndexByte(tr, 0x1b) >= 0 {
			tr = orcaAnsiRe.ReplaceAllString(tr, "")
		}
		tr = strings.TrimSpace(tr)
		if tr == "" {
			continue
		}
		if strings.HasPrefix(tr, "● ") || strings.HasPrefix(tr, "○ Thought") || strings.HasPrefix(tr, "▸ Thought") ||
			strings.HasPrefix(tr, "▾ Thought") || strings.HasPrefix(tr, "✓ ") || strings.HasPrefix(tr, "✔ ") ||
			strings.HasPrefix(tr, "```") || strings.Contains(tr, "Thought for ") {
			return false
		}
		if isOrcaPixelLogoLine(tr) {
			sawPixelLogo = true
		} else if (strings.Contains(tr, "CLI") || strings.Contains(tr, "Code") || strings.Contains(tr, "Codex") || strings.Contains(tr, "Agent") || strings.Contains(tr, "Welcome")) && isOrcaCLIBannerHeaderLine(tr) {
			sawBannerHeader = true
		}
		if _, isPrompt := isOrcaPromptPrefixLine(tr); isPrompt {
			promptsBeforeAssist++
			if promptsBeforeAssist >= 2 {
				return true
			}
			if sawPixelLogo && !sawBannerHeader {
				return true
			}
		}
	}
	return false
}

// hasAdjacentDuplicatePrompt performs a zero-allocation scan checking whether the exact same
// `> ...` or `❯ ...` prompt line repeats consecutively (separated only by blank lines).
// Unlike `strings.Count(screen, "\n> ") >= 2`, this does NOT false-trigger on clean multi-turn transcripts.
func hasAdjacentDuplicatePrompt(screen string) bool {
	checkFrom := func(lineStart int) bool {
		n := len(screen)
		nl := strings.IndexByte(screen[lineStart:], '\n')
		if nl < 0 {
			return false
		}
		tr := strings.TrimSpace(screen[lineStart : lineStart+nl])
		if len(tr) < 3 {
			return false
		}
		p2 := lineStart + nl + 1
		for p2 < n {
			nl2 := strings.IndexByte(screen[p2:], '\n')
			var ln2 string
			if nl2 >= 0 {
				ln2 = screen[p2 : p2+nl2]
				p2 += nl2 + 1
			} else {
				ln2 = screen[p2:]
				p2 = n
			}
			tr2 := strings.TrimSpace(ln2)
			if tr2 == "" {
				continue
			}
			return tr2 == tr
		}
		return false
	}

	if strings.HasPrefix(screen, "> ") || strings.HasPrefix(screen, "❯ ") {
		if checkFrom(0) {
			return true
		}
	}
	for _, needle := range []string{"\n> ", "\n❯ "} {
		pos := 0
		for pos < len(screen) {
			idx := strings.Index(screen[pos:], needle)
			if idx < 0 {
				break
			}
			lineStart := pos + idx + 1
			if checkFrom(lineStart) {
				return true
			}
			pos = lineStart + len(needle) - 1
		}
	}
	return false
}

// CleanOrcaStartupPreamble performs an O(1) startup-window check and removes PowerShell/oh-my-posh/PSReadLine
// redraw noise, duplicated startup boot banners, and trailing CLI exit-resume prompts from stored or streamed screens.
func CleanOrcaStartupPreamble(screen string) string {
	if screen == "" {
		return ""
	}
	head := screen
	if len(head) > 4096 {
		head = head[:4096]
	}
	tailCheck := screen
	if len(tailCheck) > 1024 {
		tailCheck = tailCheck[len(tailCheck)-1024:]
	}
	lowTail := strings.ToLower(tailCheck)
	hasExitNotice := strings.Contains(lowTail, "resume with") ||
		strings.Contains(lowTail, "resume this session") ||
		strings.Contains(lowTail, "to continue this session") ||
		strings.Contains(lowTail, "to resume this session") ||
		strings.Contains(lowTail, "--conversation=") ||
		strings.Contains(lowTail, "--conversation ") ||
		strings.Contains(lowTail, "--resume") ||
		strings.Contains(lowTail, "codex resume")
	hasStartupNoise := strings.Contains(head, "oh-my-posh") ||
		strings.Contains(head, "You are currently not signed in.") ||
		strings.Contains(head, "Select login method:") ||
		strings.Contains(head, "[Pasted text #") ||
		strings.Contains(head, "Windows PowerShell") ||
		strings.Contains(head, "PowerShell 7.") ||
		strings.Contains(head, "Conversations (") ||
		strings.Contains(head, "/add-dir") ||
		(strings.Contains(head, "❯") && (strings.Contains(head, "agy") || strings.Contains(head, "claude") || strings.Contains(head, "codex") || strings.Contains(head, "opencode") || strings.Contains(head, "cursor") || strings.Contains(head, "--dangerously")))
	hasDupBanner := strings.Count(head, "Antigravity CLI ") >= 2 ||
		strings.Count(head, "Claude Code") >= 2 ||
		strings.Count(head, "OpenAI Codex") >= 2 ||
		strings.Contains(head, "]750") ||
		hasDupStartupPromptInHead(head)
	hasDupChecklist := strings.Count(screen, "steps ·") >= 2 || (strings.Count(screen, "⎿") >= 2 && strings.Contains(screen, "剩余 │"))
	hasDupBlinking := strings.Count(screen, "(ctrl+o to expand)") >= 2 ||
		strings.Count(screen, "Scheduling 1 timer") >= 2 ||
		strings.Contains(screen, "Running command") ||
		strings.Contains(screen, "Running (") ||
		hasAdjacentDuplicatePrompt(screen) ||
		strings.Contains(screen, "⋮ ") ||
		strings.Contains(screen, "Question ") ||
		strings.Contains(screen, "↑/↓ Navigate") ||
		containsOrcaBrailleSpinner(screen)
	hasDupSubagent := strings.Count(screen, "Agent(") >= 2
	if !hasExitNotice && !hasStartupNoise && !hasDupBanner && !hasDupChecklist && !hasDupBlinking && !hasDupSubagent {
		return screen
	}
	lines := strings.Split(screen, "\n")
	if hasStartupNoise {
		lines = cleanOrcaStartupPreambleLines(lines)
	}
	if hasDupBanner {
		lines = collapseOrcaStartupBannerDuplicates(lines)
	}
	if hasDupChecklist {
		lines = collapseOrcaLiveChecklistDuplicates(lines)
	}
	if hasDupBlinking {
		lines = collapseOrcaBlinkingToolLineDuplicates(lines)
	}
	if hasDupSubagent {
		mainPart, footerPart := splitOrcaScreenFooter(lines)
		mainPart = collapseOrcaSubagentFooterDuplicates(mainPart)
		footerPart = keepLatestOrcaFooterSubagentBlock(footerPart)
		lines = append(append([]string(nil), mainPart...), footerPart...)
	}
	if hasExitNotice {
		lines = stripOrcaExitedResumeNoticeLines(lines)
	}
	return strings.Join(lines, "\n")
}

func mergeOrcaStreamRedrawFrame(acc, frame []string) []string {
	if len(frame) == 0 {
		return acc
	}
	if len(acc) == 0 {
		return append([]string(nil), frame...)
	}
	// 1. If `acc` was clipped mid-frame at oldestCursor (short clipped prefix only!) and `frame` is a newer fuller
	//    redraw that contains `acc`'s leading meaningful lines deeper inside `frame`, replace `acc` cleanly without ever wiping long scrollback!
	if len(acc) <= 60 {
		for ai := 0; ai < len(acc) && ai < 6; ai++ {
		if !isMeaningfulAnchorLine(acc[ai]) {
			continue
		}
		aNorm := normalizeOrcaAnchorLine(acc[ai])
		if len([]rune(aNorm)) < 6 {
			continue
		}
		for fi := 1; fi < len(frame); fi++ {
			if normalizeOrcaAnchorLine(frame[fi]) != aNorm {
				continue
			}
			// Require a second matching non-empty neighbor line or a long distinctive anchor (>=14 runes)
			secondOK := len([]rune(aNorm)) >= 14
			if !secondOK {
				for d := 1; d <= 3 && ai+d < len(acc) && fi+d < len(frame); d++ {
					na := normalizeOrcaAnchorLine(acc[ai+d])
					nf := normalizeOrcaAnchorLine(frame[fi+d])
					if na != "" && na == nf {
						secondOK = true
						break
					}
				}
			}
			if secondOK && fi > ai {
				return append([]string(nil), frame...)
			}
			break
		}
		break
	}
	}
	// 2. If `frame` starts with (or near its top matches) a line already in `acc` (including short 4-rune headings
	//    like `核心结论` when followed by a matching next non-empty line, or table col0 rows), splice in place!
	minP := max(0, len(acc)-len(frame)-160)
	maxScan := min(14, len(frame))
	for fi := 0; fi < maxScan; fi++ {
		fNorm := normalizeOrcaAnchorLine(frame[fi])
		if fNorm == "" || isOrcaTableSepLine(frame[fi]) {
			continue
		}
		fRunes := len([]rune(fNorm))
		if fRunes < 4 {
			continue
		}
		for p := len(acc) - 1; p >= minP; p-- {
			if normalizeOrcaAnchorLine(acc[p]) != fNorm {
				continue
			}
			// Verify match: either >=12 runes + 1 neighbor or >=2 non-empty neighbors (so short headings like `核心结论` match cleanly!)
			matches := 1
			matchedRunes := fRunes
			mismatches := 0
			for d := 1; d <= 5 && fi+d < len(frame) && p+d < len(acc); d++ {
				na := normalizeOrcaAnchorLine(acc[p+d])
				nf := normalizeOrcaAnchorLine(frame[fi+d])
				if na == "" && nf == "" {
					continue
				}
				if na == nf {
					matches++
					matchedRunes += len([]rune(nf))
					if matches >= 2 && matchedRunes >= 12 {
						break
					}
				} else {
					mismatches++
					break
				}
			}
			if (matches >= 2 && matchedRunes >= 12) || (mismatches == 0 && fRunes >= 16) {
				cut := max(0, p-fi)
				return spliceOrcaMainSafe(acc[:cut], frame)
			}
			// Short user prompt (`> 可以，补上。`) near the live tail followed only by transient spinner/blinking lines: splice in place!
			if (strings.HasPrefix(fNorm, "> ") || strings.HasPrefix(fNorm, "❯ ")) && len(acc)-p <= 20 {
				tailTransient := true
				for q := p + 1; q < len(acc); q++ {
					qt := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(acc[q], ""))
					if qt == "" || isOrcaBrailleSpinnerLine(qt) || isOrcaWrappedSpinnerCont(qt) {
						continue
					}
					if _, _, isB := normalizeOrcaBlinkingLineKey(acc[q]); isB {
						continue
					}
					tailTransient = false
					break
				}
				if tailTransient {
					cut := max(0, p-fi)
					return spliceOrcaMainSafe(acc[:cut], frame)
				}
			}
		}
	}
	// 3. Table-row col0 match when a streaming table re-wrapped column widths between consecutive redraw frames
	for fi := 0; fi < maxScan; fi++ {
		fCells, ok := parseOrcaBoxTableCells(frame[fi])
		if !ok || len([]rune(fCells[0])) < 4 {
			continue
		}
		for p := len(acc) - 1; p >= minP; p-- {
			aCells, aOK := parseOrcaBoxTableCells(acc[p])
			if !aOK || aCells[0] != fCells[0] {
				continue
			}
			if (len(fCells) >= 2 && len(aCells) >= 2 && commonPrefixRuneCount(fCells[1], aCells[1]) >= 4) || len([]rune(fCells[0])) >= 8 {
				cut := max(0, p-fi)
				if fi == 1 && isOrcaTableSepLine(frame[0]) && p >= 1 && strings.TrimSpace(acc[p-1]) == "" {
					cut = p - 1
				}
				return spliceOrcaMainSafe(acc[:cut], frame)
			}
		}
	}
	// 4. Disjoint sequential chunk (e.g. startup banner followed by Turn 1 prompt): preserve both!
	out := make([]string, 0, len(acc)+len(frame)+1)
	out = append(out, acc...)
	if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" {
		out = append(out, "")
	}
	out = append(out, frame...)
	return out
}

func cleanOrcaHistoryStreamLines(rawLines []string) []string {
	// Split raw PTY `--cursor` stream on footer/chrome boundaries into discrete TUI redraw frames
	// so repeated full-screen redraws during streaming (especially wide/re-wrapping tables!) collapse
	// into one clean timeline instead of stacking every partial streaming redraw on top of each other.
	var frames [][]string
	var curFrame []string
	var prevTrim string
	flushFrame := func() {
		if len(curFrame) > 0 {
			frames = append(frames, curFrame)
			curFrame = nil
		}
		prevTrim = ""
	}
	for _, ln := range rawLines {
		// Collapse CR + CSI erase sequences BEFORE stripping ANSI so `\r\x1b[2K` / `\r\x1b[K` erased spinners never resurrect!
		s := orcaAnsiRe.ReplaceAllString(collapseTerminalCarriageReturns(ln), "")
		clean := strings.TrimRight(s, " \t")
		tr := strings.TrimSpace(clean)
		if tr == "" {
			if len(curFrame) > 0 && curFrame[len(curFrame)-1] != "" {
				curFrame = append(curFrame, "")
			}
			prevTrim = ""
			continue
		}
		if isOrcaFooterOrChrome(tr) || isOrcaTransientPickerLine(tr) || isOrcaStandaloneSpinnerLine(tr) || isOrcaTransientStreamingLine(tr) {
			if isOrcaFooterOrChrome(tr) && len(curFrame) > 0 {
				flushFrame()
			}
			continue
		}
		if isOrcaShellAgentLaunchLine(tr) {
			clean = collapsePSReadLineRedrawLine(clean)
			tr = strings.TrimSpace(clean)
		}
		if tr == prevTrim {
			continue
		}
		// Collapse progressive streaming prefix redraws (e.g., partial line immediately overwritten by its longer continuation).
		if prevTrim != "" && len([]rune(prevTrim)) >= 10 && strings.HasPrefix(tr, prevTrim) && len(curFrame) > 0 {
			curFrame[len(curFrame)-1] = clean
			prevTrim = tr
			continue
		}
		prevTrim = tr
		curFrame = append(curFrame, clean)
	}
	flushFrame()

	var cleaned []string
	if len(frames) >= 2 {
		cleaned = frames[0]
		for _, f := range frames[1:] {
			cleaned = mergeOrcaStreamRedrawFrame(cleaned, f)
		}
	} else if len(frames) == 1 {
		cleaned = frames[0]
	}

	// Deduplicate any remaining TUI screen-redraw loops without footer separators: require >= 2 NON-EMPTY
	// matching consecutive lines (with combined >= 14 runes so short headings like `核心结论` + body dedup cleanly!).
	out := make([]string, 0, len(cleaned))
	recentIdx := make(map[string]int, 256)
	i := 0
	for i < len(cleaned) {
		ln := cleaned[i]
		tr := normalizeOrcaAnchorLine(ln)
		if tr != "" && len([]rune(tr)) >= 4 {
			if prevPos, ok := recentIdx[tr]; ok && len(out)-prevPos <= 140 {
				matchLen := 1
				nonEmptyMatches := 1
				matchedRunes := len([]rune(tr))
				for prevPos+matchLen < len(out) && i+matchLen < len(cleaned) {
					a := normalizeOrcaAnchorLine(out[prevPos+matchLen])
					b := normalizeOrcaAnchorLine(cleaned[i+matchLen])
					if a == b {
						if a != "" {
							nonEmptyMatches++
							matchedRunes += len([]rune(a))
						}
						matchLen++
					} else {
						break
					}
				}
				if nonEmptyMatches >= 2 && matchedRunes >= 14 {
					i += matchLen
					continue
				}
			}
		}
		if tr != "" {
			recentIdx[tr] = len(out)
		}
		out = append(out, ln)
		i++
	}
	return cleanOrcaStartupPreambleLines(collapseOrcaSubagentFooterDuplicates(collapseOrcaStartupBannerDuplicates(collapseOrcaBlinkingToolLineDuplicates(collapseOrcaLiveChecklistDuplicates(out)))))
}

func stitchOrcaHistoryAndScreen(historyRaw []string, curScreen string) string {
	histClean := cleanOrcaHistoryStreamLines(historyRaw)
	if len(histClean) == 0 {
		return curScreen
	}
	return MergeOrcaScreenHistory(strings.Join(histClean, "\n"), curScreen)
}

func countPromptLines(screen string) int {
	n := 0
	for _, ln := range strings.Split(screen, "\n") {
		tr := strings.TrimSpace(ln)
		if strings.HasPrefix(tr, "> ") && len([]rune(tr)) >= 4 {
			n++
		}
	}
	return n
}

var (
	orcaAnchorEmailRe     = regexp.MustCompile(`(?i)^[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}(?:\s+\([^)\n]{1,48}\))?$`)
	orcaAnchorDrivePathRe = regexp.MustCompile(`(?i)^(?:[a-z]:[\\/]|(?:/|~/))[^\s]{1,120}$`)
	orcaTaskDirRefRe      = regexp.MustCompile(`(?i)tasks[\\/]([a-z0-9][a-z0-9_-]{3,48})[\\/]`)
)

// isOrcaBootSplashAnchorNoise filters generic Antigravity/Claude/Codex CLI startup splash lines
// (CLI banner, account email, workspace path, model name) so a newly booted session before Turn 1
// can never fuzzy-match an unrelated older conversation via `orca search`.
func isOrcaBootSplashAnchorNoise(tr string) bool {
	if isOrcaPixelLogoLine(tr) {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(tr))
	if low == "" {
		return true
	}
	if orcaAnchorEmailRe.MatchString(low) || orcaAnchorDrivePathRe.MatchString(low) {
		return true
	}
	// Strip leading Unicode Block Elements (Claude Code / Antigravity ASCII pixel mascot: ▐▛███▛█ / ▀▀▀▀▀▀ / ▄▀ ▀▄)
	strippedLogo := strings.TrimSpace(strings.TrimLeftFunc(low, func(r rune) bool {
		return r == ' ' || r == '\t' || (r >= 0x2580 && r <= 0x259F) || r == '■' || r == '□'
	}))
	if strippedLogo == "" || orcaAnchorEmailRe.MatchString(strippedLogo) || orcaAnchorDrivePathRe.MatchString(strippedLogo) {
		return true
	}
	for _, prefix := range []string{
		"antigravity cli", "claude code", "openai codex", ">_ openai codex", "codex cli", "cursor agent",
		"to get started, describe a task", "/init -", "/status -", "/permissions -", "/model -", "/review -",
		"› ask codex", "worked for ", "gemini ", "claude ", "gpt-", "o3", "o4-",
	} {
		if strings.HasPrefix(low, prefix) || (strippedLogo != "" && strings.HasPrefix(strippedLogo, prefix)) {
			return true
		}
	}
	if strings.Contains(low, "claude code v") || strings.Contains(low, "api usage billing") || strings.Contains(low, "routing group with ") {
		return true
	}
	if strings.Contains(low, `~\appdata\local\starhelm\`) || strings.Contains(low, `~/appdata/local/starhelm/`) ||
		(strippedLogo != low && (strings.HasPrefix(strippedLogo, `~\`) || strings.HasPrefix(strippedLogo, `~/`))) {
		return true
	}
	// Claude Code pasted-text box chrome (`│ 13:01 ╔═══╗ │` / `│ ║ [ pasted text · 5 lines ] ║ │`)
	if strings.Contains(low, "[ pasted text") || strings.Contains(low, "[pasted text") ||
		(strings.ContainsAny(tr, "╔╗╚╝") && strings.Contains(tr, "═")) {
		return true
	}
	// Claude Code right-aligned collapsed-tool summary line (`Ran 13 commands, used 1 magpie ... ●`)
	if strings.HasSuffix(strings.TrimSpace(tr), "●") {
		for _, pfx := range []string{"ran ", "used ", "read ", "searched ", "explored ", "edited "} {
			if strings.HasPrefix(low, pfx) {
				return true
			}
		}
	}
	if strings.Contains(low, "for shortcuts") || strings.Contains(low, "shift+enter") || strings.Contains(low, "输入消息或") || strings.Contains(low, "ask codex to do anything") {
		return true
	}
	return false
}

func extractOrcaSearchAnchors(screen string) []string {
	var prompts []string
	var bodyLines []string
	for _, ln := range strings.Split(screen, "\n") {
		tr := strings.TrimSpace(strings.ReplaceAll(orcaAnsiRe.ReplaceAllString(ln, ""), "\u00a0", " "))
		if tr == "" || isOrcaFooterOrChrome(tr) || isOrcaBootSplashAnchorNoise(tr) {
			continue
		}
		for _, pfx := range []string{"> ", "❯ ", "› ", "›"} {
			if strings.HasPrefix(tr, pfx) && len(tr) > len(pfx) {
				q := strings.TrimSpace(strings.TrimPrefix(tr, pfx))
				if len([]rune(q)) >= 4 && !strings.HasPrefix(q, "/") && !strings.EqualFold(q, "Ask Codex to do anything") {
					prompts = append(prompts, sliceRunesPlain(q, 48))
				}
				tr = ""
				break
			}
		}
		if tr == "" {
			continue
		}
		if !strings.HasPrefix(tr, "○ ") && !strings.HasPrefix(tr, "● ") && !strings.HasPrefix(tr, "• ") && !strings.HasPrefix(tr, "◦ ") && !strings.HasPrefix(tr, "▸ ") &&
			!strings.ContainsAny(tr, "│┌┐└┘├┤┬┴┼─") && len([]rune(tr)) >= 14 {
			bodyLines = append(bodyLines, sliceRunesPlain(tr, 48))
		}
	}
	var out []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	if len(prompts) > 0 {
		add(prompts[len(prompts)-1])
		if len(prompts) > 1 {
			add(prompts[0])
		}
	}
	if len(bodyLines) > 0 {
		add(bodyLines[len(bodyLines)/2])
		add(bodyLines[len(bodyLines)-1])
	}
	if len(out) > 3 {
		out = out[:3]
	}
	return out
}

type orcaSearchResp struct {
	OK     bool `json:"ok"`
	Result struct {
		Hits []struct {
			Agent        string `json:"agent"`
			SessionID    string `json:"sessionId"`
			Title        string `json:"title"`
			MessageCount int    `json:"messageCount"`
			Source       struct {
				Presence string `json:"presence"`
				FilePath string `json:"filePath"`
			} `json:"source"`
		} `json:"hits"`
	} `json:"result"`
}

var (
	orcaResumeConvUUIDRe      = regexp.MustCompile(`(?i)(?:--conversation|--resume)\s+["']?([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})["']?`)
	transcriptMdLinkRe        = regexp.MustCompile(`\[([^\]]+)\]\([^)\r\n]+\)`)
	transcriptStripInlineMdRe = regexp.MustCompile("(?m)[`*]+|__+")
	transcriptStripStructMdRe = regexp.MustCompile("(?m)[#>❯›|│┃║▏▎▍▌▋▊┌┐└┘╭╮╰╯├┤┬┴┼─━═•●○✓✔▸▾⎿└]+")
)

func normalizeTranscriptMatchText(s string) string {
	s = orcaAnsiRe.ReplaceAllString(s, "")
	s = transcriptMdLinkRe.ReplaceAllString(s, "$1")
	// Strip inline Markdown delimiters (`code`, **bold**, __bold__) WITHOUT inserting phantom spaces
	// so `合 \`main\`、部署` normalizes identically to PTY's `合 main、部署`!
	s = transcriptStripInlineMdRe.ReplaceAllString(s, "")
	s = transcriptStripStructMdRe.ReplaceAllString(s, " ")
	// Also normalize leading list hyphens (`- foo`) without erasing hyphenated tokens
	s = strings.TrimLeft(strings.TrimSpace(s), "- ")
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// lineCoveredInNormalizedTranscript reports whether a live PTY/TUI line is already covered by
// normalized Markdown transcript text. In addition to direct whole-line substring match, it handles
// Unicode box-drawing / pipe-delimited table rows (where PTY column wrapping splits a Markdown cell
// across multiple visual lines) by verifying each substantive cell independently.
func lineCoveredInNormalizedTranscript(rawLine, normLine string, contains func(string) bool) bool {
	if normLine == "" || contains(normLine) {
		return true
	}
	plain := rawLine
	if strings.IndexByte(plain, 0x1b) >= 0 {
		plain = orcaAnsiRe.ReplaceAllString(plain, "")
	}
	if !strings.ContainsAny(plain, "│┃║|") {
		return false
	}
	parts := strings.FieldsFunc(plain, func(r rune) bool {
		return r == '│' || r == '┃' || r == '║' || r == '|'
	})
	substantive := 0
	matched := 0
	for _, p := range parts {
		cn := normalizeTranscriptMatchText(p)
		if len([]rune(cn)) < 4 {
			continue
		}
		substantive++
		if contains(cn) {
			matched++
		}
	}
	if substantive == 0 {
		return false
	}
	if substantive <= 3 {
		return matched == substantive
	}
	return matched*4 >= substantive*3
}

// alignNormalizedTranscriptAndLiveMain aligns a Markdown-backed prevMain with a live rendered TUI curMain
// using normalized (Markdown/bullet/link-stripped) text matching:
// - If curMain is fully covered by prevMain (or matches an earlier scrolled-up portion of prevMain), returns prevMain unchanged.
// - If curMain matches the tail of prevMain and also has genuinely newer lines below, appends ONLY those newer lines safely!
func alignNormalizedTranscriptAndLiveMain(prevMain, curMain []string) ([]string, bool) {
	if len(prevMain) == 0 || len(curMain) == 0 {
		return nil, false
	}
	normFull := normalizeTranscriptMatchText(strings.Join(prevMain, "\n"))
	tailStart := max(0, len(prevMain)-120)
	normTail := normalizeTranscriptMatchText(strings.Join(prevMain[tailStart:], "\n"))
	if normFull == "" {
		return nil, false
	}
	checked := 0
	matchedFull := 0
	matchedTail := 0
	lastTailMatchIdx := -1
	lastFullMatchIdx := -1
	containsTail := func(s string) bool { return strings.Contains(normTail, s) }
	containsFull := func(s string) bool { return strings.Contains(normFull, s) }
	for idx, ln := range curMain {
		if isOrcaTransientStreamingLine(ln) {
			continue
		}
		tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(ln, ""))
		if tr == "" || isOrcaBoxBorderLine(tr) {
			continue
		}
		normLn := normalizeTranscriptMatchText(ln)
		if len([]rune(normLn)) < 10 {
			continue
		}
		checked++
		if lineCoveredInNormalizedTranscript(ln, normLn, containsTail) {
			matchedTail++
			matchedFull++
			lastTailMatchIdx = idx
			lastFullMatchIdx = idx
		} else if lineCoveredInNormalizedTranscript(ln, normLn, containsFull) {
			matchedFull++
			lastFullMatchIdx = idx
		}
	}
	if checked == 0 {
		// Short lines (<10 runes) may still carry genuinely new content (e.g. "OK", "Done", short errors)
		for _, ln := range curMain {
			if isOrcaTransientStreamingLine(ln) {
				continue
			}
			tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(ln, ""))
			if tr == "" || isOrcaBoxBorderLine(tr) {
				continue
			}
			normLn := normalizeTranscriptMatchText(ln)
			if len([]rune(normLn)) >= 2 && !lineCoveredInNormalizedTranscript(ln, normLn, containsTail) {
				return nil, false
			}
		}
		return prevMain, true
	}
	// User scrolled UP in Orca (matches earlier part of prevMain, not tail):
	// Only treat as scrolled-up if no substantial unmatched live lines follow lastFullMatchIdx!
	if matchedFull >= 2 && matchedTail == 0 {
		trailingNew := 0
		for _, ln := range curMain[lastFullMatchIdx+1:] {
			if isOrcaTransientStreamingLine(ln) {
				continue
			}
			if len([]rune(normalizeTranscriptMatchText(ln))) >= 4 {
				trailingNew++
			}
		}
		if trailingNew <= 2 {
			return prevMain, true
		}
		return nil, false
	}
	if matchedTail == 0 {
		return nil, false
	}
	// Check whether any meaningful new lines exist AFTER the last matched line in curMain
	cutIdx := lastFullMatchIdx
	if lastTailMatchIdx > cutIdx {
		cutIdx = lastTailMatchIdx
	}
	// Guard against a single incidental match near the bottom dropping substantial brand-new lines above cutIdx
	if matchedTail < 2 && cutIdx > 0 {
		unmatchedBefore := 0
		for _, ln := range curMain[:cutIdx] {
			if isOrcaTransientStreamingLine(ln) {
				continue
			}
			tr := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(ln, ""))
			if tr == "" || isOrcaBoxBorderLine(tr) {
				continue
			}
			norm := normalizeTranscriptMatchText(ln)
			if len([]rune(norm)) >= 4 && !lineCoveredInNormalizedTranscript(ln, norm, containsFull) {
				unmatchedBefore++
			}
		}
		if unmatchedBefore >= 3 {
			return nil, false
		}
	}
	tailSlice := curMain[cutIdx+1:]
	hasNewContent := false
	for _, ln := range tailSlice {
		if isOrcaTransientStreamingLine(ln) {
			continue
		}
		if len([]rune(normalizeTranscriptMatchText(ln))) >= 4 {
			hasNewContent = true
			break
		}
	}
	if !hasNewContent {
		return prevMain, true
	}
	// Only append genuinely newer lines after the last tail match (fence-safe!)
	return spliceOrcaMainSafe(prevMain, tailSlice), true
}

// orcaNewMainHasFreshTail reports whether newMain ends with genuinely brand-new meaningful lines
// that do NOT appear anywhere in prevMain's recent tail (e.g. when a TUI collapses earlier expanded
// tool calls into `… N more actions …` and continues streaming new steps below).
func orcaNewMainHasFreshTail(prevMain, newMain []string) bool {
	if len(newMain) == 0 {
		return false
	}
	prevSet := make(map[string]bool, min(len(prevMain), 400))
	startPrev := max(0, len(prevMain)-400)
	for i := startPrev; i < len(prevMain); i++ {
		if norm := normalizeOrcaAnchorLine(prevMain[i]); len([]rune(norm)) >= 8 {
			prevSet[norm] = true
		}
	}
	checked := 0
	unseen := 0
	for i := len(newMain) - 1; i >= 0 && checked < 4; i-- {
		if !isMeaningfulAnchorLine(newMain[i]) {
			continue
		}
		norm := normalizeOrcaAnchorLine(newMain[i])
		if len([]rune(norm)) < 8 {
			continue
		}
		checked++
		if !prevSet[norm] {
			unseen++
		}
	}
	return checked > 0 && unseen > 0
}

// isScrolledUpOrcaViewport detects when a newly read `--screen` frame is merely an earlier slice of
// prevMain (because the user scrolled up in Orca Desktop) with substantial newer history still below it.
// Crucially, it inspects ALL meaningful anchors across newMain (including its tail): if newMain ends
// with brand-new lines not present in prevMain, it is live new output — NEVER a scrolled-up viewport!
func isScrolledUpOrcaViewport(prevMain, newMain []string) bool {
	if len(prevMain) <= len(newMain)+6 || len(newMain) == 0 {
		return false
	}
	// If prevMain's tail merely contains a leaked live steps checklist that was stripped in newMain,
	// trim that transient checklist before comparing so a live frame is never mistaken for scrolled-up!
	effectivePrevEnd := stripOrcaLiveChecklistFooter(prevMain, len(prevMain))
	if effectivePrevEnd <= len(newMain)+6 {
		return false
	}
	var anchors []string
	for _, ln := range newMain {
		if !isMeaningfulAnchorLine(ln) {
			continue
		}
		norm := normalizeOrcaAnchorLine(ln)
		if len([]rune(norm)) >= 10 {
			anchors = append(anchors, norm)
		}
	}
	if len(anchors) < 2 {
		return false
	}
	prevNorm := make([]string, effectivePrevEnd)
	for i := 0; i < effectivePrevEnd; i++ {
		prevNorm[i] = normalizeOrcaAnchorLine(prevMain[i])
	}
	searchLimit := effectivePrevEnd - 6
	for start := 0; start < searchLimit; start++ {
		if prevNorm[start] != anchors[0] {
			continue
		}
		windowEnd := min(effectivePrevEnd, start+len(newMain)+16)
		hits := 1
		lastPos := start
		lastMatchedAnchorIdx := 0
		ai := 1
		for j := start + 1; j < windowEnd && ai < len(anchors); j++ {
			if prevNorm[j] == anchors[ai] {
				hits++
				lastPos = j
				lastMatchedAnchorIdx = ai
				ai++
			}
		}
		// True scrolled-up viewport: almost all anchors match in order within prevMain (allowing at most
		// 1 bottom-clipped edge line) AND the matched region ends well above prevMain's newest tail.
		unmatchedTailAnchors := (len(anchors) - 1) - lastMatchedAnchorIdx
		if hits >= 2 && lastPos < effectivePrevEnd-6 && unmatchedTailAnchors <= 1 && hits*4 >= len(anchors)*3 {
			return true
		}
	}
	return false
}

// combineOrcaTranscriptWithLiveFrame uses the authoritative Turn 1..N structured transcript as the
// SINGLE source of truth for conversation body, appends strictly post-anchor unflushed live lines
// ONLY when verified overlap exists (never falling back to MergeOrcaScreenHistory), and appends
// single-frame live footer/status chrome.
func combineOrcaTranscriptWithLiveFrame(transcriptHist, curScreen string) string {
	transcriptHist = strings.TrimSpace(transcriptHist)
	curScreen = strings.TrimSpace(curScreen)
	if transcriptHist == "" {
		return curScreen
	}
	if curScreen == "" {
		return transcriptHist
	}
	tMain, _ := splitOrcaScreenFooter(strings.Split(transcriptHist, "\n"))
	if len(tMain) == 0 {
		return curScreen
	}
	curMain, curFooter := splitOrcaScreenFooter(strings.Split(curScreen, "\n"))
	curMain = stripOrcaTransientStreamingLines(curMain)
	if stitched, ok := alignNormalizedTranscriptAndLiveMain(tMain, curMain); ok {
		cleanFooter := cleanOrcaSingleFrameFooter(curFooter)
		combined := make([]string, 0, len(stitched)+len(cleanFooter))
		combined = append(combined, stitched...)
		if len(cleanFooter) > 0 {
			combined = append(combined, cleanFooter...)
		}
		return formatOrcaTranscriptScreen(combined)
	}
	// If the live viewport STILL begins with the CLI boot banner (nothing scrolled off top yet) and had zero
	// overlap with transcriptHist, transcriptHist cannot belong to this session — NEVER glue it above the banner!
	if linesStartWithCLIBanner(curMain) {
		return curScreen
	}
	return ComposeOrcaTranscriptScreen(tMain, curScreen)
}

func upgradeToFullTranscriptPath(fp string) string {
	clean := filepath.Clean(fp)
	if strings.EqualFold(filepath.Base(clean), "transcript.jsonl") {
		full := filepath.Join(filepath.Dir(clean), "transcript_full.jsonl")
		if fi, err := os.Stat(full); err == nil && !fi.IsDir() && fi.Size() > 0 {
			return full
		}
	}
	return clean
}

// transcriptOwnedByTaskID verifies that a candidate JSONL transcript actually belongs to StarHelm's taskID
// (its Turn-1 prompt / title references `tasks/<taskID>` or `tasks\<taskID>`), preventing false hits from
// unrelated conversations that merely discussed the task ID in a later reply.
func transcriptOwnedByTaskID(filePath, title, taskID string) bool {
	tid := strings.ToLower(strings.TrimSpace(taskID))
	if tid == "" {
		return false
	}
	needleSlash := "tasks/" + tid
	needleBack := `tasks\` + tid
	lowTitle := strings.ToLower(title)
	if strings.Contains(lowTitle, needleSlash) || strings.Contains(lowTitle, needleBack) {
		return true
	}
	f, err := os.Open(filePath)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 32*1024)
	n, _ := f.Read(buf)
	lowHead := strings.ToLower(string(buf[:n]))
	return strings.Contains(lowHead, needleSlash) || strings.Contains(lowHead, needleBack) || strings.Contains(lowHead, `tasks\\`+tid)
}

// transcriptOwnedByDifferentTask reports whether a transcript file clearly belongs to some OTHER
// StarHelm task (its head references `tasks/<otherID>/...` where otherID != taskID).
func transcriptOwnedByDifferentTask(filePath, title, taskID string) bool {
	tid := strings.ToLower(strings.TrimSpace(taskID))
	if tid == "" {
		return false
	}
	if transcriptOwnedByTaskID(filePath, title, taskID) {
		return false
	}
	f, err := os.Open(filePath)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 32*1024)
	n, _ := f.Read(buf)
	head := strings.ReplaceAll(string(buf[:n]), `\\`, `\`)
	for _, m := range orcaTaskDirRefRe.FindAllStringSubmatch(head, 8) {
		if len(m) >= 2 && strings.ToLower(strings.TrimSpace(m[1])) != tid {
			return true
		}
	}
	return false
}

// transcriptFirstPromptMatchesTitle checks whether a JSONL transcript's very first user turn
// starts with the StarHelm task title (handling `<USER_REQUEST>\n<title>` and plain `<title>` prompts)
// so local tasks without `tasks/<id>` file references still recover reliably when CLIs summarize `h.Title`.
func transcriptFirstPromptMatchesTitle(filePath, wantNorm, wantCore string) bool {
	if filePath == "" || (wantNorm == "" && wantCore == "") {
		return false
	}
	f, err := os.Open(filePath)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 16*1024)
	n, _ := f.Read(buf)
	if n <= 0 {
		return false
	}
	// Inspect only the first non-empty JSONL record (Turn 1 user prompt).
	head := string(buf[:n])
	firstLine := head
	if nl := strings.IndexByte(head, '\n'); nl > 0 {
		firstLine = head[:nl]
	}
	var rec struct {
		Type    string `json:"type"`
		Role    string `json:"role"`
		Content any    `json:"content"`
		Message struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(firstLine), &rec); err != nil {
		return false
	}
	isUser := strings.EqualFold(rec.Type, "USER_INPUT") ||
		strings.EqualFold(rec.Role, "user") ||
		strings.EqualFold(rec.Message.Role, "user")
	if !isUser {
		return false
	}
	var text string
	if s, ok := rec.Content.(string); ok {
		text = s
	} else if s, ok := rec.Message.Content.(string); ok {
		text = s
	}
	if text == "" {
		return false
	}
	text = strings.TrimSpace(text)
	if idx := strings.Index(text, "<USER_REQUEST>"); idx >= 0 {
		text = strings.TrimSpace(text[idx+len("<USER_REQUEST>"):])
	}
	normPrompt := normalizeOrcaTitleKey(text)
	if wantNorm != "" && len([]rune(wantNorm)) >= 6 && strings.HasPrefix(normPrompt, wantNorm) {
		return true
	}
	if wantCore != "" && len([]rune(wantCore)) >= 6 && strings.HasPrefix(normPrompt, wantCore) {
		return true
	}
	return false
}

// loadOrcaTranscriptHistory resolves the active terminal's full Turn 1..N conversation transcript via:
// 1) Direct UUID path from resumeCmd (0ms),
// 2) Exact StarHelm taskID match via `orca search <taskID> --json` (6ms, auto-upgraded to transcript_full.jsonl),
// 3) Normalized Markdown-stripped anchor match via `orca worktree ps` + `orca search --json` (only when taskID == "").
func loadOrcaTranscriptHistory(ctx context.Context, exePath, termID, taskID, resumeCmd, curScreen string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	allowedDirs := []string{
		normWinPath(filepath.Join(home, ".gemini")),
		normWinPath(filepath.Join(home, ".claude")),
		normWinPath(filepath.Join(home, ".codex")),
	}
	isSafeTranscriptPath := func(fp string) bool {
		norm := normWinPath(fp)
		if !strings.HasSuffix(strings.ToLower(norm), ".jsonl") {
			return false
		}
		for _, root := range allowedDirs {
			if root == "" {
				continue
			}
			rPrefix := root + string(os.PathSeparator)
			if strings.HasPrefix(norm, rPrefix) {
				return true
			}
		}
		return false
	}

	// Tier 0: Direct Antigravity transcript lookup when resumeCmd already carries `--conversation <uuid>` (0ms).
	// Always guard against stale/misbound resumeCmd pointing to a DIFFERENT conversation: verify either
	// Turn-1 ownership (`tasks/<taskID>`) OR live-screen overlap before trusting the candidate transcript!
	if m := orcaResumeConvUUIDRe.FindStringSubmatch(strings.TrimSpace(resumeCmd)); len(m) >= 2 {
		convUUID := strings.TrimSpace(m[1])
		for _, fname := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
			candPath := filepath.Join(home, ".gemini", "antigravity-cli", "brain", convUUID, ".system_generated", "logs", fname)
			if isSafeTranscriptPath(candPath) {
				if fi, statErr := os.Stat(candPath); statErr == nil && !fi.IsDir() && fi.Size() > 0 {
					if taskID != "" && transcriptOwnedByDifferentTask(candPath, "", taskID) {
						break
					}
					owned := taskID != "" && transcriptOwnedByTaskID(candPath, "", taskID)
					if lines := parseAgentTranscriptLines(ctx, candPath); len(lines) > 0 {
						if owned || strings.TrimSpace(curScreen) == "" {
							return formatOrcaTranscriptScreen(lines)
						}
						// Without Turn-1 taskID ownership, require positive live-screen text overlap
						// (at least one meaningful anchor from curScreen must appear in the transcript!)
						if len(extractOrcaSearchAnchors(curScreen)) > 0 {
							curMain, _ := splitOrcaScreenFooter(strings.Split(curScreen, "\n"))
							curMain = stripOrcaTransientStreamingLines(curMain)
							if _, aligned := alignNormalizedTranscriptAndLiveMain(lines, curMain); aligned {
								return formatOrcaTranscriptScreen(lines)
							}
						}
						// Mismatched conversation (neither owns taskID nor overlaps live screen): reject and fall through!
						break
					}
				}
			}
		}
	}

	screenAnchors := extractOrcaSearchAnchors(curScreen)
	anchors := make([]string, 0, len(screenAnchors)+4)
	taskID = strings.TrimSpace(taskID)
	if taskID != "" {
		// StarHelm-owned task: ONLY search by its authoritative taskID so a freshly booting session
		// (before Turn 1 is sent/indexed) can never fuzzy-match an unrelated older conversation.
		anchors = append(anchors, taskID)
	} else {
		anchors = append(anchors, screenAnchors...)
	}

	// Query `orca worktree ps` briefly for agent type & conversation title (used to filter/verify the exact session!)
	var agentType, convName string
	if termID != "" {
		psCtx, psCancel := context.WithTimeout(ctx, 2*time.Second)
		psRaw, _, _ := runCmdSplitOutput(psCtx, "", "", exePath, "worktree", "ps", "--limit", "30", "--json")
		psCancel()
		var ps struct {
			Result struct {
				Worktrees []struct {
					Agents []struct {
						Address          string `json:"address"`
						AgentType        string `json:"agentType"`
						ConversationName string `json:"conversationName"`
						Prompt           string `json:"prompt"`
					} `json:"agents"`
				} `json:"worktrees"`
			} `json:"result"`
		}
		if json.Unmarshal(psRaw, &ps) == nil {
			for _, wt := range ps.Result.Worktrees {
				for _, ag := range wt.Agents {
					if strings.EqualFold(strings.TrimSpace(ag.Address), termID) {
						agentType = strings.ToLower(strings.TrimSpace(ag.AgentType))
						convName = strings.TrimSpace(ag.ConversationName)
						if taskID == "" {
							if ag.Prompt != "" && len([]rune(ag.Prompt)) >= 6 {
								anchors = append(anchors, sliceRunesPlain(strings.TrimSpace(ag.Prompt), 48))
							}
							if convName != "" && len([]rune(convName)) >= 4 {
								anchors = append(anchors, sliceRunesPlain(convName, 48))
							}
						}
						break
					}
				}
			}
		}
	}
	if len(anchors) == 0 {
		return ""
	}

	normScreenAnchors := make([]string, 0, len(screenAnchors))
	for _, sa := range screenAnchors {
		if n := normalizeTranscriptMatchText(sa); len([]rune(n)) >= 6 {
			normScreenAnchors = append(normScreenAnchors, n)
		}
	}

	seenPaths := map[string]bool{}
	for _, q := range anchors {
		if ctx.Err() != nil {
			break
		}
		args := []string{"search", q, "--scope", "all", "--limit", "8", "--sort", "relevance", "--json"}
		if agentType != "" {
			args = append(args, "--agent", agentType)
		}
		sCtx, sCancel := context.WithTimeout(ctx, 3*time.Second)
		raw, _, _ := runCmdSplitOutput(sCtx, "", "", exePath, args...)
		sCancel()
		var sr orcaSearchResp
		if json.Unmarshal(raw, &sr) != nil || len(sr.Result.Hits) == 0 {
			continue
		}
		type cand struct {
			fp        string
			title     string
			score     int
			exactTask bool
		}
		bySess := map[string]cand{}
		order := make([]string, 0, len(sr.Result.Hits))
		for _, h := range sr.Result.Hits {
			fp := strings.TrimSpace(h.Source.FilePath)
			if fp == "" {
				continue
			}
			fp = upgradeToFullTranscriptPath(fp)
			if !isSafeTranscriptPath(fp) {
				continue
			}
			if _, statErr := os.Stat(fp); statErr != nil {
				continue
			}
			if taskID != "" && transcriptOwnedByDifferentTask(fp, h.Title, taskID) {
				continue
			}
			key := h.SessionID
			if key == "" {
				key = fp
			}
			prev, exists := bySess[key]
			isFull := strings.HasSuffix(strings.ToLower(fp), "transcript_full.jsonl")
			if !exists {
				order = append(order, key)
			}
			exactTask := taskID != "" && transcriptOwnedByTaskID(fp, h.Title, taskID)
			if !exists || isFull || (exactTask && !prev.exactTask) {
				sc := 0
				if exactTask {
					sc += 100
				}
				if convName != "" && strings.Contains(strings.ToLower(h.Title), strings.ToLower(convName)) {
					sc += 10
				}
				if isFull {
					sc += 1
				}
				bySess[key] = cand{fp: fp, title: h.Title, score: max(sc, prev.score), exactTask: exactTask || prev.exactTask}
			}
		}
		bestLines := []string(nil)
		bestScore := -1
		for _, k := range order {
			c := bySess[k]
			if seenPaths[c.fp] {
				continue
			}
			seenPaths[c.fp] = true
			// For StarHelm-owned tasks, strictly require exact taskID ownership — never paint another session!
			if taskID != "" && !c.exactTask {
				continue
			}
			lines := parseAgentTranscriptLines(ctx, c.fp)
			if len(lines) == 0 {
				continue
			}
			joined := strings.Join(lines, "\n")
			normJoined := normalizeTranscriptMatchText(joined)
			anchorHits := 0
			for _, sa := range normScreenAnchors {
				if sa != "" && strings.Contains(normJoined, sa) {
					anchorHits++
				}
			}
			// For ad-hoc non-taskID fuzzy hits, require at least one real screen anchor AND >=1 match.
			if !c.exactTask && (len(normScreenAnchors) == 0 || anchorHits == 0) {
				continue
			}
			totalScore := c.score + anchorHits*5
			if totalScore > bestScore {
				bestScore = totalScore
				bestLines = lines
			}
		}
		if len(bestLines) > 0 {
			return formatOrcaTranscriptScreen(bestLines)
		}
	}
	return ""
}

func extractUserRequestBody(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.Index(s, "<USER_REQUEST>"); idx >= 0 {
		s = s[idx+len("<USER_REQUEST>"):]
		if end := strings.Index(s, "</USER_REQUEST>"); end >= 0 {
			s = s[:end]
		}
	}
	if idx := strings.Index(s, "<ADDITIONAL_METADATA>"); idx >= 0 {
		s = s[:idx]
	}
	return strings.TrimSpace(s)
}

func sliceRunesPlain(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}

// formatAssistantTranscriptLines formats an assistant Markdown turn for terminal display:
// outside fenced code blocks, converts Markdown blockquotes (`> text` / bare `>`) into `│ text`
// (matching Antigravity CLI's own visual quote bar) so assistant quotes are NEVER misclassified
// as blue user-prompt bubbles (`> ...`), and auto-closes any dangling code fence at turn end.
func formatAssistantTranscriptLines(raw string) []string {
	rawLines := strings.Split(strings.TrimSpace(raw), "\n")
	lines := make([]string, len(rawLines))
	for i, rln := range rawLines {
		lines[i] = strings.TrimRight(rln, "\r")
	}
	out := make([]string, 0, len(lines)+1)
	var tr orcaFenceTracker
	for i, ln := range lines {
		wasOpen := tr.open
		toggled := tr.step(lines, i, false)
		if toggled || wasOpen {
			out = append(out, ln)
			continue
		}
		trimmed := strings.TrimSpace(ln)
		if trimmed == ">" {
			out = append(out, "│")
			continue
		}
		if strings.HasPrefix(trimmed, "> ") {
			lead := ln[:len(ln)-len(strings.TrimLeft(ln, " \t"))]
			out = append(out, lead+"│ "+strings.TrimPrefix(trimmed, "> "))
			continue
		}
		out = append(out, ln)
	}
	if tr.open && tr.n >= 3 {
		out = append(out, strings.Repeat(string(tr.ch), tr.n))
	}
	return out
}

func isTranscriptSyntheticImageMetaLine(s string) bool {
	tr := strings.TrimSpace(s)
	low := strings.ToLower(tr)
	if !strings.HasSuffix(low, "]") {
		return false
	}
	return strings.HasPrefix(low, "[image: original ") ||
		strings.HasPrefix(low, "[image: source:") ||
		strings.HasPrefix(low, "[image \"") ||
		strings.HasPrefix(low, "[image #")
}

func isTranscriptSystemWrapperOnly(s string) bool {
	tr := strings.TrimSpace(s)
	if tr == "" ||
		strings.HasPrefix(tr, "Base directory for this skill:") ||
		strings.HasPrefix(tr, "<local-command-") && strings.Contains(tr, "</local-command-") ||
		isCodexInjectedSystemPrompt(tr) {
		return true
	}
	// Strip known AGY/Codex/Claude paired system wrapper blocks and AGY's system-message preamble prose
	// before checking whether any genuine user content remains.
	rem := stripInlineTranscriptSystemTags(tr)
	if strings.HasPrefix(rem, "The following is a <SYSTEM_MESSAGE> not actually sent by the user.") {
		if nl := strings.IndexByte(rem, '\n'); nl >= 0 {
			rem = strings.TrimSpace(rem[nl+1:])
		} else {
			rem = ""
		}
	}
	if rem == "" {
		return true
	}
	// Reject Claude Code / AGY synthetic tool-result image coordinate metadata notes
	allImgMeta := true
	for _, ln := range strings.Split(rem, "\n") {
		lt := strings.TrimSpace(ln)
		if lt == "" {
			continue
		}
		if !isTranscriptSyntheticImageMetaLine(lt) {
			allImgMeta = false
			break
		}
	}
	return allImgMeta
}

// parseAgentTranscriptLines reads a local Antigravity, Claude Code, or Codex JSONL transcript and formats
// user prompts, compact tool summaries, and assistant responses into clean native terminal lines.
func parseAgentTranscriptLines(ctx context.Context, filePath string) []string {
	p := newTranscriptIncrementalParser()
	if _, _, _, _, ok := p.FeedFile(ctx, filePath); !ok {
		return nil
	}
	return p.SnapshotLines()
}

var (
	orcaTokenMeterLineRe     = regexp.MustCompile(`(?i)(?:^|\s)\d+(?:\.\d+)?[km]\s*/\s*\d+(?:\.\d+)?[km](?:\s*\(\s*\d*(?:\.\d*)?%?\s*\)?)?(?:\s|$)`)
	orcaCursorResidueLineRe  = regexp.MustCompile(`^\s{6,}\d{1,4}(?:\.\d+)?%?\s*$`)
)

func isOrcaCursorResidueStatusLine(raw string) bool {
	plain := orcaAnsiRe.ReplaceAllString(raw, "")
	return orcaCursorResidueLineRe.MatchString(plain)
}

// isOrcaFooterOrChrome reports whether a terminal line is transient TUI chrome (status bar, spinner footer,
// hint/tip bar, horizontal divider) that should NOT pollute the milestone step log or sidebar subtitle.
func isOrcaFooterOrChrome(s string) bool {
	s = strings.TrimSpace(orcaAnsiRe.ReplaceAllString(s, ""))
	if s == "" {
		return true
	}
	if strings.ContainsAny(s, "\ue0b0\ue0b2\ue0b4\ue0b6") {
		return true
	}
	if isOrcaInlineActionChrome(s) {
		return true
	}
	low := strings.ToLower(s)
	// Collapse wide terminal right-padding spaces & NBSP before length-gating footer hint rows
	// (e.g. "? for shortcuts   <130 spaces>   auto · Gemini 4 Neon · high · 2 subagent(s)").
	compactLow := strings.Join(strings.Fields(low), " ")
	if isClaudeCustomStatusBarLine(compactLow) {
		return true
	}
	// Context token meter status bar (complete or right-edge truncated by PTY width, e.g. "79.7K/1.0M (17.1%" or "8   79.7K/1.0M (17.1")
	if len([]rune(compactLow)) <= 160 && !strings.ContainsAny(s, "。，！？") && orcaTokenMeterLineRe.MatchString(compactLow) {
		return true
	}
	// Never treat Markdown table separator rows (`| --- | --- |`) or callout box borders (`╭───╮`) as disposable chrome.
	if (strings.Contains(s, "|") && strings.Contains(s, "-")) || strings.ContainsAny(s, "╭╮╰╯") {
		return false
	}
	if len([]rune(compactLow)) <= 220 {
		for _, kw := range []string{
			"press up to edit", "press esc again", "press ctrl+c again", "double-tap esc", "? for shortcuts", "剩余 │", "重置:", "subagent(s)", "working ·", "timer running",
			"queued follow-up inputs", "shift+← to answer", "shift+<- to answer",
		} {
			if strings.Contains(compactLow, kw) {
				return true
			}
		}
		// Check live CLI spinners (including Codex `• Working (12s • esc to interrupt)` / Claude `• Doodling…`)
		// and Codex startup permission banner (`permissions: YOLO mode`) BEFORE isProseBullet excludes `• `.
		if isOrcaClaudeSpinnerStatusLine(s) || isOrcaTransientStreamingLine(s) ||
			strings.HasPrefix(compactLow, "permissions: ") && len([]rune(compactLow)) <= 48 {
			return true
		}
		// Match shortcut hints strictly when formatted as TUI footer hints (not inside Chinese/English prose or bullets)
		isProseBullet := strings.HasPrefix(s, "- ") || strings.HasPrefix(s, "* ") || strings.HasPrefix(s, "• ") ||
			strings.HasPrefix(s, "● ") || strings.HasPrefix(s, "▸ ") ||
			strings.HasPrefix(s, "> ") || strings.HasPrefix(s, "❯ ") || strings.HasPrefix(s, "› ")
		if (!isProseBullet && (strings.Contains(compactLow, "esc to cancel") || strings.Contains(compactLow, "esc to interrupt") || strings.Contains(compactLow, "shift+tab") || strings.Contains(compactLow, "bypass permissions")) && !strings.ContainsAny(s, "。，！？")) ||
			strings.HasPrefix(compactLow, "tip:") || strings.HasPrefix(compactLow, "└ tip:") ||
			compactLow == "working..." || compactLow == "generating..." {
			return true
		}
	}
	if isOrcaLiveStepsHeaderLine(s) {
		return true
	}
	// Mode/model footer line right below input box: e.g. "auto · Gemini 4 Neon · high", "plan · Claude ..."
	for _, pfx := range []string{"auto ·", "plan ·", "default ·", "request-review ·", "ask ·", "accept edits ·"} {
		if strings.HasPrefix(compactLow, pfx) {
			return true
		}
	}
	// Subagent or background shell task live footer line:
	if isOrcaLiveSubagentLine(s) || isOrcaLiveBgTaskHeaderLine(s) {
		return true
	}
	// Do not misclassify short Markdown horizontal rules (`---`, `===`) as TUI chrome; require >= 8 chars or box-drawing glyphs.
	ruleChars := 0
	hasBoxRule := false
	for _, r := range s {
		if r == '─' || r == '━' || r == '═' {
			hasBoxRule = true
			ruleChars++
			continue
		}
		if r == '-' || r == '=' || r == '_' {
			ruleChars++
			continue
		}
		if r == ' ' || r == '\t' || r == '>' {
			continue
		}
		return false
	}
	return hasBoxRule || ruleChars >= 8
}

// extractOrcaCurrentActivity picks the most meaningful single-line status for the sidebar row subtitle.
func extractOrcaCurrentActivity(lines []string) string {
	mainLines, _ := splitOrcaScreenFooter(lines)
	if len(mainLines) > 0 {
		lines = mainLines
	}
	for i := len(lines) - 1; i >= 0; i-- {
		s := strings.Join(strings.Fields(orcaAnsiRe.ReplaceAllString(lines[i], "")), " ")
		if isOrcaFooterOrChrome(s) {
			continue
		}
		// Prefer active/completed semantic action lines
		if strings.HasPrefix(s, "○ ") || strings.HasPrefix(s, "● ") || strings.HasPrefix(s, "✓ ") || strings.HasPrefix(s, "✔ ") {
			s = strings.TrimSpace(strings.TrimSuffix(s, "(ctrl+o to expand)"))
			return truncateLine(strings.TrimLeft(s, "○●✓✔ "), 96)
		}
	}
	for i := len(lines) - 1; i >= 0; i-- {
		s := strings.Join(strings.Fields(orcaAnsiRe.ReplaceAllString(lines[i], "")), " ")
		if isOrcaFooterOrChrome(s) || isOrcaPixelLogoLine(s) || isOrcaCLIBannerHeaderLine(s) || isOrcaBootSplashAnchorNoise(s) {
			continue
		}
		if _, isPrompt := isOrcaPromptPrefixLine(s); isPrompt {
			continue
		}
		return truncateLine(s, 96)
	}
	return ""
}

// extractOrcaMilestones extracts newly completed top-level action lines (e.g., "● Explored 4 files (...)",
// "● Used ...", "✓ ...") from the rendered terminal screen so the Step Timeline stays clean and non-spammy.
func extractOrcaMilestones(lines []string) []string {
	mainLines, _ := splitOrcaScreenFooter(lines)
	if len(mainLines) > 0 {
		lines = mainLines
	}
	var out []string
	for _, ln := range lines {
		trim := strings.TrimSpace(orcaAnsiRe.ReplaceAllString(ln, ""))
		if trim == "" || isOrcaFooterOrChrome(trim) {
			continue
		}
		if strings.HasPrefix(trim, "● ") || strings.HasPrefix(trim, "✓ ") || strings.HasPrefix(trim, "✔ ") {
			s := strings.Join(strings.Fields(trim), " ")
			s = strings.TrimSpace(strings.TrimSuffix(s, "(ctrl+o to expand)"))
			// Skip transient subagent status lines even if border char was stripped
			if strings.Contains(s, "Agent(") && (strings.Contains(s, "Working") || strings.Contains(s, "Reading") ||
				strings.Contains(s, "Messaging") || strings.Contains(s, "Thinking") ||
				strings.Contains(s, "Searching") || strings.Contains(s, "Executing") || strings.Contains(s, "Running")) {
				continue
			}
			out = append(out, truncateLine(s, 240))
		}
	}
	return out
}

// cleanOrcaTerminalTail filters out TUI separator bars, Powerline statusline glyphs, and footer hints
// so StarHelm's step stream & desktop sync preview show actual agent output rather than TUI chrome.
func cleanOrcaTerminalTail(lines []string, maxLines int) string {
	if len(lines) == 0 || maxLines <= 0 {
		return ""
	}
	var cleaned []string
	for _, ln := range lines {
		s := strings.Join(strings.Fields(ln), " ")
		if isOrcaFooterOrChrome(s) {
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

// truncateMarkdown preserves full multi-line Markdown structure (headings, lists, tables, fenced code blocks)
// while capping pathological payloads at max runes.
func truncateMarkdown(s string, max int) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\r\n", "\n")
	if max <= 0 {
		return s
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return strings.TrimRight(string(r[:max]), " \t\n") + "\n\n…"
}
