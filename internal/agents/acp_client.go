package agents

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"starhelm/internal/domain"
	"starhelm/internal/sysutil"
)

// acpRPCMessage represents a JSON-RPC 2.0 frame exchanged over stdio with an ACP-compliant agent
// (such as DeepSeek Harness `dsh --profile acp` or Cursor CLI `agent acp`).
type acpRPCMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *acpRPCError    `json:"error,omitempty"`
}

type acpRPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type acpSession struct {
	spec       RunSpec
	buildCmd   func(ctx context.Context, spec RunSpec) *exec.Cmd
	emit       func(AgentEvent)
	detachable bool

	ctx    context.Context
	cancel context.CancelFunc

	proc            *sysutil.HiddenStreamProcess
	stdin           io.WriteCloser
	writeMu         sync.Mutex
	stderrWg        sync.WaitGroup
	procMu          sync.Mutex
	procWaitStarted bool
	procDone        bool
	cleanupOnce     sync.Once

	nextID atomic.Int64

	pendingMu     sync.Mutex
	pending       map[string]chan acpRPCMessage
	closed        bool

	permTurnMu    sync.Mutex
	permMu        sync.Mutex
	permWaitCh    chan string // receives user approval text when blocked on a permission checkpoint

	turnMu        sync.Mutex
	mu            sync.Mutex

	sessionID     string
	running       bool
	aborted       bool
	detached      bool
	completed     bool
	turnPreempted bool
	msgBuf        strings.Builder
	lastBeat      time.Time
	pendingQueued []string
}

func startACPSession(spec RunSpec, buildCmd func(ctx context.Context, spec RunSpec) *exec.Cmd, emit func(AgentEvent)) (*acpSession, error) {
	ctx, cancel := context.WithCancel(context.Background())
	s := &acpSession{
		spec:       spec,
		buildCmd:   buildCmd,
		emit:       emit,
		detachable: true,
		ctx:        ctx,
		cancel:     cancel,
		pending:    make(map[string]chan acpRPCMessage),
		running:    true,
	}

	cmd := buildCmd(ctx, spec)
	exe := cmd.Path
	if exe == "" && len(cmd.Args) > 0 {
		exe = cmd.Args[0]
	}
	var args []string
	if len(cmd.Args) > 1 {
		args = cmd.Args[1:]
	}
	dir := cmd.Dir
	if spec.WorkDir != "" {
		dir = spec.WorkDir
	}
	proc, err := sysutil.StartHiddenProcess(ctx, exe, args, dir, cmd.Env)
	if err != nil {
		cancel()
		return nil, fmt.Errorf("启动 ACP 进程失败: %w", err)
	}
	s.proc = proc
	s.stdin = proc.Stdin

	var stderrBuf strings.Builder
	var stderrMu sync.Mutex
	s.stderrWg.Add(1)
	go func() {
		defer s.stderrWg.Done()
		readLinesBounded(proc.Stderr, 256*1024, func(line string) {
			ln := strings.TrimSpace(line)
			if ln != "" {
				stderrMu.Lock()
				if stderrBuf.Len() < 4096 {
					stderrBuf.WriteString(ln + "\n")
				}
				stderrMu.Unlock()
			}
		})
	}()

	go s.readLoop(proc.Stdout)
	go s.bootstrapAndRun(func() string {
		stderrMu.Lock()
		defer stderrMu.Unlock()
		return strings.TrimSpace(stderrBuf.String())
	})
	return s, nil
}

func (s *acpSession) SessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID
}

func (s *acpSession) Detachable() bool { return s.detachable }

func (s *acpSession) UpdateRunConfig(model, effort string, mode domain.PermissionMode, sandbox, agySettings string) {
	s.mu.Lock()
	m := strings.TrimSpace(model)
	modelChanged := m != s.spec.Model
	s.spec.Model = m
	s.spec.Effort = strings.TrimSpace(effort)
	if mode != "" {
		s.spec.PermissionMode = mode
	}
	s.spec.Sandbox = strings.TrimSpace(sandbox)
	sid := s.sessionID
	active := !s.aborted && !s.detached && !s.completed
	s.mu.Unlock()
	if modelChanged && m != "" && sid != "" && active {
		go func() {
			mCtx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
			defer cancel()
			_, _ = s.call(mCtx, "session/set_model", map[string]any{
				"sessionId": sid,
				"modelId":   m,
			})
		}()
	}
}

func (s *acpSession) DrainPendingPrompts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pendingQueued) == 0 {
		return nil
	}
	out := append([]string(nil), s.pendingQueued...)
	s.pendingQueued = nil
	return out
}

func (s *acpSession) cleanupProcess() {
	s.cleanupOnce.Do(func() {
		// Cancel context FIRST (also signals StartHiddenProcess's ctx watcher if Wait() is already running),
		// then serialize proc.Kill() under s.procMu so Kill() never races with proc.Wait().
		s.cancel()
		s.procMu.Lock()
		if !s.procDone && !s.procWaitStarted && s.proc != nil {
			_ = s.proc.Kill()
		}
		s.procMu.Unlock()
		s.writeMu.Lock()
		if s.stdin != nil {
			_ = s.stdin.Close()
			s.stdin = nil
		}
		s.writeMu.Unlock()
	})
}

func (s *acpSession) Abort() error {
	s.mu.Lock()
	s.aborted = true
	s.completed = true
	s.pendingQueued = nil
	sid := s.sessionID
	s.mu.Unlock()

	s.permMu.Lock()
	if s.permWaitCh != nil {
		select {
		case s.permWaitCh <- "__ABORT__":
		default:
		}
	}
	s.permMu.Unlock()

	if sid != "" {
		// Best-effort non-blocking cancel notice with short timeout so a wedged child stdin never hangs Abort().
		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = s.sendNotification("session/cancel", map[string]any{"sessionId": sid})
		}()
		select {
		case <-done:
		case <-time.After(150 * time.Millisecond):
		}
	}
	s.cleanupProcess()
	return nil
}

func (s *acpSession) Detach() error {
	s.mu.Lock()
	s.detached = true
	s.completed = true
	s.pendingQueued = nil
	s.mu.Unlock()
	s.cleanupProcess()
	return nil
}

func (s *acpSession) SendInput(ctx context.Context, text string) error {
	s.mu.Lock()
	if s.aborted || s.detached || s.completed {
		s.mu.Unlock()
		return errors.New("当前 ACP 会话已结束或已分离")
	}
	s.mu.Unlock()

	// If currently paused waiting on an ACP permission checkpoint, route reply directly there.
	s.permMu.Lock()
	ch := s.permWaitCh
	s.permMu.Unlock()
	if ch != nil {
		select {
		case ch <- text:
			return nil
		default:
		}
	}

	s.mu.Lock()
	if s.aborted || s.detached || s.completed {
		s.mu.Unlock()
		return errors.New("当前 ACP 会话已结束或已分离")
	}
	if s.running {
		s.pendingQueued = append(s.pendingQueued, text)
		s.mu.Unlock()
		return nil
	}
	s.running = true
	s.mu.Unlock()

	go s.runPromptLoop(text)
	return nil
}

// SendInputImmediate preempts an active ACP turn via JSON-RPC `session/cancel` (keeping the session intact)
// and immediately runs the urgent follow-up prompt.
func (s *acpSession) SendInputImmediate(ctx context.Context, text string) error {
	s.mu.Lock()
	if s.aborted || s.detached || s.completed {
		s.mu.Unlock()
		return errors.New("当前 ACP 会话已结束或已分离")
	}
	s.mu.Unlock()

	s.permMu.Lock()
	ch := s.permWaitCh
	s.permMu.Unlock()
	if ch != nil {
		select {
		case ch <- text:
			return nil
		default:
		}
	}

	s.mu.Lock()
	if s.aborted || s.detached || s.completed {
		s.mu.Unlock()
		return errors.New("当前 ACP 会话已结束或已分离")
	}
	if !s.running {
		s.running = true
		s.mu.Unlock()
		go s.runPromptLoop(text)
		return nil
	}
	sid := s.sessionID
	s.pendingQueued = append([]string{text}, s.pendingQueued...)
	s.turnPreempted = true
	s.mu.Unlock()

	if sid != "" {
		_ = s.sendJSON(map[string]any{
			"jsonrpc": "2.0",
			"method":  "session/cancel",
			"params":  map[string]any{"sessionId": sid},
		})
	}
	return nil
}

func (s *acpSession) bootstrapAndRun(getStderr func() string) {
	initCtx, initCancel := context.WithTimeout(s.ctx, 25*time.Second)
	_, err := s.call(initCtx, "initialize", map[string]any{
		"protocolVersion": 1,
		"clientCapabilities": map[string]any{
			"fs": map[string]any{"readTextFile": false, "writeTextFile": false},
		},
		"clientInfo": map[string]any{
			"name":    "StarHelm",
			"version": "1.0.0",
		},
	})
	initCancel()
	if err != nil {
		s.failSession(fmt.Sprintf("ACP 初始化失败: %v%s", err, formatStderrSuffix(getStderr())))
		return
	}

	s.mu.Lock()
	cwd := strings.TrimSpace(s.spec.WorkDir)
	prevSID := strings.TrimSpace(s.spec.ResumeSessionID)
	fullPrompt := s.spec.Prompt
	resumePrompt := strings.TrimSpace(s.spec.ResumePrompt)
	initModel := strings.TrimSpace(s.spec.Model)
	s.mu.Unlock()

	if cwd == "" {
		cwd, _ = os.Getwd()
	}

	var sid string
	resumedExisting := false
	// Try resuming previous session if supported by the agent
	if prevSID != "" {
		lCtx, lCancel := context.WithTimeout(s.ctx, 15*time.Second)
		_, lErr := s.call(lCtx, "session/load", map[string]any{
			"sessionId":  prevSID,
			"cwd":        cwd,
			"mcpServers": []any{},
		})
		lCancel()
		if lErr == nil {
			sid = prevSID
			resumedExisting = true
		}
	}

	if sid == "" {
		nCtx, nCancel := context.WithTimeout(s.ctx, 25*time.Second)
		resRaw, nErr := s.call(nCtx, "session/new", map[string]any{
			"cwd":        cwd,
			"mcpServers": []any{},
		})
		nCancel()
		if nErr != nil {
			s.failSession(fmt.Sprintf("ACP 创建会话失败: %v%s", nErr, formatStderrSuffix(getStderr())))
			return
		}
		var newRes struct {
			SessionID string `json:"sessionId"`
		}
		_ = json.Unmarshal(resRaw, &newRes)
		sid = strings.TrimSpace(newRes.SessionID)
		if sid == "" {
			sid = "acp_" + uuid.NewString()[:8]
		}
	}

	s.mu.Lock()
	s.sessionID = sid
	s.mu.Unlock()
	s.emit(AgentEvent{Kind: EventSessionID, SessionID: sid})
	s.emitStep("TOOL", fmt.Sprintf("ACP 会话已建立 (%s)", sid), "")

	// Apply model override if requested and supported (best-effort)
	if initModel != "" {
		mCtx, mCancel := context.WithTimeout(s.ctx, 5*time.Second)
		_, _ = s.call(mCtx, "session/set_model", map[string]any{
			"sessionId": sid,
			"modelId":   initModel,
		})
		mCancel()
	}

	initialPrompt := fullPrompt
	if resumedExisting && resumePrompt != "" {
		initialPrompt = resumePrompt
	}
	s.runPromptLoop(initialPrompt)
}

func (s *acpSession) runPromptLoop(prompt string) {
	s.turnMu.Lock()
	defer s.turnMu.Unlock()

	curPrompt := prompt
	for {
		s.mu.Lock()
		if s.aborted || s.detached || s.completed {
			s.running = false
			s.mu.Unlock()
			return
		}
		s.running = true
		s.msgBuf.Reset()
		sid := s.sessionID
		s.mu.Unlock()

		_, err := s.call(s.ctx, "session/prompt", map[string]any{
			"sessionId": sid,
			"prompt": []map[string]any{
				{"type": "text", "text": curPrompt},
			},
		})

		s.mu.Lock()
		aborted := s.aborted
		detached := s.detached
		preempted := s.turnPreempted
		s.turnPreempted = false
		finalMsg := strings.TrimSpace(s.msgBuf.String())
		var nextPrompt string
		if len(s.pendingQueued) > 0 && (err == nil || preempted) && !aborted && !detached {
			nextPrompt = s.pendingQueued[0]
			s.pendingQueued = s.pendingQueued[1:]
		} else {
			s.running = false
			s.completed = true
		}
		s.mu.Unlock()

		if aborted || detached {
			return
		}
		if finalMsg != "" {
			s.emitStep("OUT", truncateMarkdown(finalMsg, 16000), "")
		}
		if nextPrompt != "" {
			curPrompt = nextPrompt
			continue
		}
		if err != nil {
			s.cleanupProcess()
			s.emit(AgentEvent{Kind: EventFailed, Error: fmt.Sprintf("ACP 执行失败: %v", err)})
			return
		}

		summary := finalMsg
		if summary == "" {
			summary = "已完成执行，请核对工作区改动与验证结果。"
		}
		s.cleanupProcess()
		s.emit(AgentEvent{
			Kind:         EventCompleted,
			SessionID:    sid,
			Summary:      truncateMarkdown(summary, 16000),
			VerifyResult: "请核对上方步骤流中的本地构建与单测结果",
		})
		return
	}
}

func (s *acpSession) failSession(msg string) {
	s.mu.Lock()
	aborted := s.aborted
	detached := s.detached
	s.running = false
	s.completed = true
	s.mu.Unlock()
	s.cleanupProcess()
	if !aborted && !detached {
		s.emit(AgentEvent{Kind: EventFailed, Error: msg})
	}
}

func (s *acpSession) sendJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if s.stdin == nil {
		return errors.New("ACP stdin closed")
	}
	_, err = s.stdin.Write(b)
	return err
}

func (s *acpSession) sendNotification(method string, params any) error {
	raw, _ := json.Marshal(params)
	return s.sendJSON(acpRPCMessage{
		JSONRPC: "2.0",
		Method:  method,
		Params:  raw,
	})
}

func (s *acpSession) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	idNum := s.nextID.Add(1)
	idKey := fmt.Sprintf("%d", idNum)
	idRaw := json.RawMessage(idKey)
	ch := make(chan acpRPCMessage, 1)

	s.pendingMu.Lock()
	if s.closed {
		s.pendingMu.Unlock()
		return nil, errors.New("ACP 连接已断开")
	}
	s.pending[idKey] = ch
	s.pendingMu.Unlock()

	defer func() {
		s.pendingMu.Lock()
		delete(s.pending, idKey)
		s.pendingMu.Unlock()
	}()

	rawParams, _ := json.Marshal(params)
	if err := s.sendJSON(acpRPCMessage{
		JSONRPC: "2.0",
		ID:      idRaw,
		Method:  method,
		Params:  rawParams,
	}); err != nil {
		return nil, err
	}

	select {
	case resp, ok := <-ch:
		if !ok {
			return nil, errors.New("ACP 连接已断开")
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("RPC error %d: %s", resp.Error.Code, resp.Error.Message)
		}
		return resp.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *acpSession) readLoop(r io.Reader) {
	defer func() {
		s.pendingMu.Lock()
		s.closed = true
		for k, ch := range s.pending {
			close(ch)
			delete(s.pending, k)
		}
		s.pendingMu.Unlock()
		s.stderrWg.Wait()
		s.procMu.Lock()
		s.procWaitStarted = true
		proc := s.proc
		s.procMu.Unlock()
		if proc != nil {
			_ = proc.Wait()
		}
		s.procMu.Lock()
		s.procDone = true
		s.procMu.Unlock()
	}()

	br := bufio.NewReaderSize(r, 64*1024)
	readLinesBounded(br, 2*1024*1024, func(line string) {
		line = strings.TrimSpace(line)
		if line == "" {
			return
		}
		var msg acpRPCMessage
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			// Non-JSON diagnostic line emitted by CLI
			if len(line) < 400 {
				s.emitStep("OUT", truncateLine(line, 240), line)
			}
			return
		}
		// 1. Response to one of our outgoing requests
		if msg.Method == "" && len(msg.ID) > 0 {
			idKey := normalizeJSONID(msg.ID)
			s.pendingMu.Lock()
			ch := s.pending[idKey]
			s.pendingMu.Unlock()
			if ch != nil {
				select {
				case ch <- msg:
				default:
				}
			}
			return
		}
		// 2. Notification from agent (e.g., session/update)
		if msg.Method != "" && len(msg.ID) == 0 {
			s.handleNotification(msg.Method, msg.Params)
			return
		}
		// 3. Server-to-client request (e.g., session/request_permission)
		if msg.Method != "" && len(msg.ID) > 0 {
			go s.handleServerRequest(msg)
		}
	})
}

func normalizeJSONID(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	return strings.Trim(s, `"`)
}

func (s *acpSession) handleNotification(method string, params json.RawMessage) {
	if method != "session/update" {
		return
	}
	var env struct {
		Update map[string]any `json:"update"`
	}
	if err := json.Unmarshal(params, &env); err != nil || env.Update == nil {
		return
	}
	upd := env.Update
	kind, _ := upd["sessionUpdate"].(string)
	if kind == "" {
		kind, _ = upd["type"].(string)
	}
	switch kind {
	case "agent_message_chunk":
		txt := extractACPContentText(upd["content"])
		if txt != "" {
			shouldBeat := false
			s.mu.Lock()
			if s.msgBuf.Len() < 64*1024 {
				s.msgBuf.WriteString(txt)
			}
			if time.Since(s.lastBeat) >= 2*time.Second {
				s.lastBeat = time.Now()
				shouldBeat = true
			}
			s.mu.Unlock()
			if shouldBeat {
				s.emit(AgentEvent{Kind: EventHeartbeat})
			}
		}
	case "agent_thought_chunk":
		txt := extractACPContentText(upd["content"])
		if txt != "" {
			shouldBeat := false
			s.mu.Lock()
			if time.Since(s.lastBeat) >= 2*time.Second {
				s.lastBeat = time.Now()
				shouldBeat = true
			}
			s.mu.Unlock()
			if shouldBeat {
				s.emit(AgentEvent{Kind: EventHeartbeat})
			}
		}
	case "tool_call":
		title, _ := upd["title"].(string)
		if title == "" {
			title, _ = upd["name"].(string)
		}
		toolKind, _ := upd["kind"].(string)
		stepKind := "TOOL"
		if strings.Contains(strings.ToLower(toolKind), "exec") || strings.Contains(strings.ToLower(title), "bash") || strings.Contains(strings.ToLower(title), "shell") {
			stepKind = "CMD"
		}
		if title != "" {
			s.emitStep(stepKind, truncateLine(title, 220), "")
		}
	case "tool_call_update":
		status, _ := upd["status"].(string)
		title, _ := upd["title"].(string)
		if (status == "completed" || status == "failed") && title != "" {
			prefix := "完成："
			if status == "failed" {
				prefix = "失败："
			}
			s.emitStep("TOOL", truncateLine(prefix+title, 220), "")
		}
	case "plan":
		s.emitStep("THINK", "智能体已更新执行计划", "")
	}
}

func extractACPContentText(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case map[string]any:
		if t, ok := x["text"].(string); ok {
			return t
		}
	case []any:
		var b strings.Builder
		for _, item := range x {
			if m, ok := item.(map[string]any); ok {
				if t, ok := m["text"].(string); ok {
					b.WriteString(t)
				}
			}
		}
		return b.String()
	}
	return ""
}

func (s *acpSession) handleServerRequest(msg acpRPCMessage) {
	switch msg.Method {
	case "session/request_permission":
		var req struct {
			ToolCall struct {
				Title string `json:"title"`
				Kind  string `json:"kind"`
			} `json:"toolCall"`
			Options []struct {
				OptionID string `json:"optionId"`
				Name     string `json:"name"`
				Kind     string `json:"kind"` // allow_once | allow_always | reject_once | reject_always
			} `json:"options"`
		}
		_ = json.Unmarshal(msg.Params, &req)

		findOption := func(fallbackFirst bool, kinds ...string) string {
			for _, want := range kinds {
				for _, opt := range req.Options {
					if strings.EqualFold(opt.Kind, want) {
						return opt.OptionID
					}
				}
			}
			if fallbackFirst && len(req.Options) > 0 {
				return req.Options[0].OptionID
			}
			return ""
		}

		s.mu.Lock()
		mode := s.spec.PermissionMode
		s.mu.Unlock()
		if mode == "" {
			mode = domain.PermAutonomousLocal
		}

		title := strings.TrimSpace(req.ToolCall.Title)
		highRisk, matched := DetectHighRiskAction(title + " " + req.ToolCall.Kind)
		needAsk := mode == domain.PermEditable || (mode == domain.PermAutonomousLocal && highRisk)
		if mode == domain.PermReadOnly {
			kLow := strings.ToLower(req.ToolCall.Kind)
			if (kLow == "read" || kLow == "search") && !highRisk {
				s.replyPermission(msg.ID, findOption(true, "allow_once", "allow_always"))
			} else {
				s.replyPermission(msg.ID, findOption(false, "reject_once", "reject_always"))
			}
			return
		}
		if !needAsk {
			s.replyPermission(msg.ID, findOption(true, "allow_once", "allow_always"))
			return
		}

		s.permTurnMu.Lock()
		defer s.permTurnMu.Unlock()

		s.mu.Lock()
		stopped := s.aborted || s.detached || s.completed
		s.mu.Unlock()
		if stopped || s.ctx.Err() != nil {
			s.replyPermissionCancelled(msg.ID)
			return
		}

		ch := make(chan string, 1)
		s.permMu.Lock()
		s.permWaitCh = ch
		s.permMu.Unlock()
		defer func() {
			s.permMu.Lock()
			if s.permWaitCh == ch {
				s.permWaitCh = nil
			}
			s.permMu.Unlock()
		}()

		cpKind := "permission"
		cpTitle := "ACP 权限确认"
		promptTitle := "授权确认：" + truncateLine(title, 180)
		if highRisk {
			cpKind = "high_risk"
			cpTitle = fmt.Sprintf("高危动作拦截（%s）", matched)
			promptTitle = fmt.Sprintf("检测到高危动作（%s），请确认是否放行：%s", matched, truncateLine(title, 160))
		}
		cp := &domain.Checkpoint{
			ID:        "cp_" + uuid.NewString()[:8],
			TaskID:    s.spec.TaskID,
			RunID:     s.spec.RunID,
			Kind:      cpKind,
			Title:     cpTitle,
			Prompt:    promptTitle,
			Command:   truncateLine(title, 400),
			HighRisk:  highRisk,
			Options:   []string{"放行该动作并继续", "拒绝并跳过该动作"},
			CreatedAt: time.Now().UTC(),
		}
		s.emit(AgentEvent{Kind: EventCheckpoint, Checkpoint: cp})

		select {
		case reply := <-ch:
			if reply == "__ABORT__" {
				s.replyPermissionCancelled(msg.ID)
				return
			}
			if strings.Contains(reply, "拒绝") || strings.Contains(strings.ToLower(reply), "reject") || strings.Contains(strings.ToLower(reply), "deny") {
				s.replyPermission(msg.ID, findOption(false, "reject_once", "reject_always"))
			} else {
				s.replyPermission(msg.ID, findOption(true, "allow_once", "allow_always"))
			}
			s.emit(AgentEvent{Kind: EventCheckpointCleared})
		case <-s.ctx.Done():
			s.replyPermissionCancelled(msg.ID)
		}
	default:
		// Acknowledge unknown optional client methods gracefully with method-not-found
		_ = s.sendJSON(acpRPCMessage{
			JSONRPC: "2.0",
			ID:      msg.ID,
			Error:   &acpRPCError{Code: -32601, Message: "method not supported by StarHelm client"},
		})
	}
}

func (s *acpSession) replyPermission(reqID json.RawMessage, optionID string) {
	if optionID == "" {
		s.replyPermissionCancelled(reqID)
		return
	}
	res, _ := json.Marshal(map[string]any{
		"outcome": map[string]any{
			"outcome":  "selected",
			"optionId": optionID,
		},
	})
	_ = s.sendJSON(acpRPCMessage{JSONRPC: "2.0", ID: reqID, Result: res})
}

func (s *acpSession) replyPermissionCancelled(reqID json.RawMessage) {
	res, _ := json.Marshal(map[string]any{
		"outcome": map[string]any{"outcome": "cancelled"},
	})
	_ = s.sendJSON(acpRPCMessage{JSONRPC: "2.0", ID: reqID, Result: res})
}

func (s *acpSession) emitStep(kind, title, raw string) {
	now := time.Now()
	s.emit(AgentEvent{
		Kind: EventStep,
		Step: &domain.StepEvent{
			TaskID:    s.spec.TaskID,
			RunID:     s.spec.RunID,
			Timestamp: now.Local().Format("15:04:05"),
			Kind:      kind,
			Title:     title,
			Raw:       truncateLine(raw, 2000),
			CreatedAt: now.UTC(),
		},
	})
}

func formatStderrSuffix(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return "（" + truncateLine(s, 240) + "）"
}
