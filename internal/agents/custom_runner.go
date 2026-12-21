package agents

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"starhelm/internal/domain"
	"starhelm/internal/sysutil"
)

// customHistoryStore preserves recent in-memory conversation history per custom session ID
// so rework/follow-up turns can cleanly resume context while remaining bounded in memory.
var (
	customHistoryMu    sync.Mutex
	customHistoryCache = map[string][]llmMessage{}
	customHistoryOrder []string
)

const maxCachedCustomSessions = 64

func loadCustomHistory(sid string) []llmMessage {
	customHistoryMu.Lock()
	defer customHistoryMu.Unlock()
	h := customHistoryCache[sid]
	if len(h) == 0 {
		return nil
	}
	return append([]llmMessage(nil), h...)
}

func saveCustomHistory(sid string, hist []llmMessage) {
	if sid == "" || len(hist) == 0 {
		return
	}
	cp := sanitizeBalancedCustomHistory(hist)
	if len(cp) == 0 {
		return
	}
	if len(cp) > 80 {
		cp = cp[len(cp)-80:]
		// Never slice onto an orphaned `tool` or `assistant` message; advance to first `user` turn boundary.
		for len(cp) > 0 && cp[0].Role != "user" {
			cp = cp[1:]
		}
	}
	if len(cp) == 0 {
		return
	}
	customHistoryMu.Lock()
	defer customHistoryMu.Unlock()
	if _, exists := customHistoryCache[sid]; !exists {
		customHistoryOrder = append(customHistoryOrder, sid)
		for len(customHistoryOrder) > maxCachedCustomSessions {
			old := customHistoryOrder[0]
			customHistoryOrder = customHistoryOrder[1:]
			delete(customHistoryCache, old)
		}
	}
	customHistoryCache[sid] = cp
}

// sanitizeBalancedCustomHistory trims trailing user messages, incomplete assistant+tool_calls,
// and trailing tool-result turns (along with their assistant tool_calls) so resumed sessions always
// end on a plain assistant reply and never produce adjacent `tool -> user` / `user -> user` turns (HTTP 400).
func sanitizeBalancedCustomHistory(hist []llmMessage) []llmMessage {
	cp := append([]llmMessage(nil), hist...)
	for len(cp) > 0 {
		last := cp[len(cp)-1]
		if last.Role == "user" {
			cp = cp[:len(cp)-1]
			continue
		}
		if last.Role == "assistant" && len(last.ToolCalls) > 0 {
			cp = cp[:len(cp)-1]
			continue
		}
		if last.Role == "tool" {
			// Saved history is only loaded to append a new user turn; drop any trailing tool block + its assistant tool_calls.
			i := len(cp) - 1
			for i >= 0 && cp[i].Role == "tool" {
				i--
			}
			if i >= 0 && cp[i].Role == "assistant" && len(cp[i].ToolCalls) > 0 {
				cp = cp[:i]
			} else {
				cp = cp[:i+1]
			}
			continue
		}
		break
	}
	return cp
}

// CustomAgentRunner runs user-defined LLM agent stations (`custom:<id>`) using StarHelm's built-in
// OpenAI-compatible & Anthropic-compatible streaming tool-call loop with toggleable local tools and MCP mounting.
type CustomAgentRunner struct{}

func (r *CustomAgentRunner) StationID() domain.StationID {
	return domain.StationID(domain.CustomStationPrefix)
}

// NewCustomAgentHTTPTransport clones http.DefaultTransport (preserving system proxy,
// 30s dial timeout, and 10s TLS handshake timeout) and configures bounded response-header
// and idle connection timeouts for custom LLM agent HTTP calls.
func NewCustomAgentHTTPTransport() *http.Transport {
	var tr *http.Transport
	if base, ok := http.DefaultTransport.(*http.Transport); ok && base != nil {
		tr = base.Clone()
	} else {
		tr = &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}
	}
	if tr.Proxy == nil {
		tr.Proxy = http.ProxyFromEnvironment
	}
	if tr.DialContext == nil {
		tr.DialContext = (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext
	}
	if tr.TLSHandshakeTimeout == 0 {
		tr.TLSHandshakeTimeout = 10 * time.Second
	}
	tr.ResponseHeaderTimeout = 90 * time.Second
	tr.IdleConnTimeout = 60 * time.Second
	return tr
}

func (r *CustomAgentRunner) Start(ctx context.Context, spec RunSpec, emit func(AgentEvent)) (SessionHandle, error) {
	if spec.CustomAgent == nil {
		return nil, errors.New("缺少自定义智能体配置")
	}
	ca := *spec.CustomAgent
	if strings.TrimSpace(ca.BaseURL) == "" || strings.TrimSpace(ca.Model) == "" {
		return nil, errors.New("自定义智能体未配置 Base URL 或模型名")
	}
	sessCtx, cancel := context.WithCancel(context.Background())
	sid := strings.TrimSpace(spec.ResumeSessionID)
	var restoredHistory []llmMessage
	if sid != "" {
		restoredHistory = loadCustomHistory(sid)
	} else {
		sid = "ca_" + uuid.NewString()[:10]
	}
	s := &customAgentSession{
		spec:      spec,
		cfg:       ca,
		emit:      emit,
		ctx:       sessCtx,
		cancel:    cancel,
		sessionID: sid,
		httpClient: &http.Client{
			Transport: NewCustomAgentHTTPTransport(),
		},
		mcpMgr:  NewMCPManager(),
		history: restoredHistory,
		running: true,
	}
	prompt := spec.Prompt
	if len(restoredHistory) > 0 && strings.TrimSpace(spec.ResumePrompt) != "" {
		prompt = spec.ResumePrompt
	}
	go s.startAndRun(prompt)
	return s, nil
}

type llmMessage struct {
	Role       string        `json:"role"` // system | user | assistant | tool
	Content    string        `json:"content,omitempty"`
	ToolCalls  []llmToolCall `json:"tool_calls,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
	ToolName   string        `json:"tool_name,omitempty"`
}

type llmToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"` // JSON object string
}

type customAgentSession struct {
	spec       RunSpec
	cfg        domain.CustomAgentConfig
	emit       func(AgentEvent)
	ctx        context.Context
	cancel     context.CancelFunc
	sessionID  string
	httpClient *http.Client
	mcpMgr     *MCPManager

	turnMu        sync.Mutex
	mu            sync.Mutex
	history       []llmMessage
	running       bool
	aborted       bool
	detached      bool
	completed     bool
	turnPreempted bool
	turnCancel    context.CancelFunc
	lastBeat      time.Time
	pendingQ      []string
	permMu        sync.Mutex
	permWaitCh    chan string
}

func (s *customAgentSession) SessionID() string { return s.sessionID }
func (s *customAgentSession) Detachable() bool  { return true }

func (s *customAgentSession) UpdateRunConfig(model, effort string, mode domain.PermissionMode, sandbox, agySettings string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.spec.Model = strings.TrimSpace(model)
	if mode != "" {
		s.spec.PermissionMode = mode
	}
}

func (s *customAgentSession) DrainPendingPrompts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.pendingQ) == 0 {
		return nil
	}
	out := append([]string(nil), s.pendingQ...)
	s.pendingQ = nil
	return out
}

func (s *customAgentSession) Abort() error {
	s.mu.Lock()
	s.aborted = true
	s.completed = true
	s.pendingQ = nil
	s.mu.Unlock()

	s.permMu.Lock()
	if s.permWaitCh != nil {
		select {
		case s.permWaitCh <- "__ABORT__":
		default:
		}
	}
	s.permMu.Unlock()

	s.cancel()
	s.mcpMgr.Close()
	if s.httpClient != nil {
		s.httpClient.CloseIdleConnections()
	}
	return nil
}

func (s *customAgentSession) Detach() error {
	s.mu.Lock()
	s.detached = true
	s.completed = true
	s.pendingQ = nil
	s.mu.Unlock()
	s.cancel()
	s.mcpMgr.Close()
	if s.httpClient != nil {
		s.httpClient.CloseIdleConnections()
	}
	return nil
}

func (s *customAgentSession) SendInput(ctx context.Context, text string) error {
	s.mu.Lock()
	if s.aborted || s.detached || s.completed {
		s.mu.Unlock()
		return errors.New("当前自定义智能体会话已结束")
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
		return errors.New("当前自定义智能体会话已结束")
	}
	if s.running {
		s.pendingQ = append(s.pendingQ, text)
		s.mu.Unlock()
		return nil
	}
	s.running = true
	s.mu.Unlock()

	go s.runTurnLoop(text)
	return nil
}

// SendInputImmediate interrupts the in-flight LLM call cleanly (preserving full conversation history)
// and immediately runs the urgent user message as the next turn.
func (s *customAgentSession) SendInputImmediate(ctx context.Context, text string) error {
	s.mu.Lock()
	if s.aborted || s.detached || s.completed {
		s.mu.Unlock()
		return errors.New("当前自定义智能体会话已结束")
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
		return errors.New("当前自定义智能体会话已结束")
	}
	if !s.running {
		s.running = true
		s.mu.Unlock()
		go s.runTurnLoop(text)
		return nil
	}
	s.pendingQ = append([]string{text}, s.pendingQ...)
	s.turnPreempted = true
	tc := s.turnCancel
	s.mu.Unlock()
	if tc != nil {
		tc()
	}
	return nil
}

func (s *customAgentSession) startAndRun(initialPrompt string) {
	s.emit(AgentEvent{Kind: EventSessionID, SessionID: s.sessionID})

	// Mount enabled MCP servers if configured
	if len(s.spec.MCPServers) > 0 {
		s.emitStep("TOOL", fmt.Sprintf("正在连接 %d 个 MCP 服务…", len(s.spec.MCPServers)), "")
		warnings := s.mcpMgr.ConnectAll(s.ctx, s.spec.MCPServers)
		for _, w := range warnings {
			s.emitStep("SYSTEM", w, "")
		}
		if tools := s.mcpMgr.ToolDefs(); len(tools) > 0 {
			s.emitStep("TOOL", fmt.Sprintf("已挂载 %d 个 MCP 工具", len(tools)), "")
		}
	}

	s.runTurnLoop(initialPrompt)
}

func mergePreemptedPrompt(base string, queued []string) string {
	cur := base
	for _, item := range queued {
		nextPrompt := strings.TrimSpace(item)
		if nextPrompt == "" {
			continue
		}
		if strings.TrimSpace(cur) != "" {
			cur = cur + "\n\n[补充/纠偏指令]\n" + nextPrompt
		} else {
			cur = nextPrompt
		}
	}
	return cur
}

func (s *customAgentSession) runTurnLoop(prompt string) {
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
		if s.turnPreempted && len(s.pendingQ) > 0 {
			curPrompt = mergePreemptedPrompt(curPrompt, s.pendingQ)
			s.pendingQ = nil
			s.turnPreempted = false
		}
		s.running = true
		s.history = append(s.history, llmMessage{Role: "user", Content: curPrompt})
		s.mu.Unlock()

		finalText, err := s.executeAgentTurns()

		s.mu.Lock()
		aborted := s.aborted
		detached := s.detached
		preempted := s.turnPreempted
		s.turnPreempted = false
		if preempted {
			s.history = sanitizeBalancedCustomHistory(s.history)
		}
		histSnap := append([]llmMessage(nil), s.history...)
		var nextPrompt string
		if (err == nil || preempted) && !aborted && !detached && len(s.pendingQ) > 0 {
			if !preempted {
				s.history = sanitizeBalancedCustomHistory(s.history)
			}
			nextPrompt = s.pendingQ[0]
			s.pendingQ = s.pendingQ[1:]
		} else {
			s.running = false
			s.completed = true
		}
		s.mu.Unlock()

		saveCustomHistory(s.sessionID, histSnap)

		if aborted || detached {
			s.mcpMgr.Close()
			s.cancel()
			if s.httpClient != nil {
				s.httpClient.CloseIdleConnections()
			}
			return
		}
		if nextPrompt != "" {
			curPrompt = nextPrompt
			continue
		}
		if err != nil {
			s.mcpMgr.Close()
			s.cancel()
			if s.httpClient != nil {
				s.httpClient.CloseIdleConnections()
			}
			s.emit(AgentEvent{Kind: EventFailed, Error: err.Error()})
			return
		}

		summary := strings.TrimSpace(finalText)
		if summary == "" {
			summary = "已完成执行。"
		}
		// Cleanly tear down mounted stdio MCP subprocesses & idle HTTP sockets once the turn completes;
		// follow-up turns restore history from customHistoryCache and reconnect MCPs on demand.
		s.mcpMgr.Close()
		s.cancel()
		if s.httpClient != nil {
			s.httpClient.CloseIdleConnections()
		}
		verifyRes := "已完成内容生成，请核对上方对话流中的成果与草稿"
		if s.cfg.ToolsEnabled {
			verifyRes = "请核对上方步骤流中的本地构建与单测结果"
		}
		s.emit(AgentEvent{
			Kind:         EventCompleted,
			SessionID:    s.sessionID,
			Summary:      truncateMarkdown(summary, 16000),
			VerifyResult: verifyRes,
		})
		return
	}
}

func (s *customAgentSession) emitHeartbeatThrottled() {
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

func (s *customAgentSession) isBuiltinToolAllowed(name string) bool {
	if !s.cfg.ToolsEnabled {
		return false
	}
	if len(s.cfg.EnabledTools) == 0 {
		for _, t := range domain.DefaultBuiltinTools() {
			if t == name {
				return true
			}
		}
		return false
	}
	for _, t := range s.cfg.EnabledTools {
		if strings.EqualFold(strings.TrimSpace(t), name) {
			return true
		}
	}
	return false
}

func (s *customAgentSession) activeTools() []AgentToolDef {
	s.mu.Lock()
	mode := s.spec.PermissionMode
	s.mu.Unlock()
	if mode == "" {
		mode = s.cfg.DefaultMode
	}
	if mode == "" {
		mode = domain.PermAutonomousLocal
	}

	var defs []AgentToolDef
	if s.cfg.ToolsEnabled {
		allowed := make(map[string]bool)
		if len(s.cfg.EnabledTools) == 0 {
			for _, t := range domain.DefaultBuiltinTools() {
				allowed[t] = true
			}
		} else {
			for _, t := range s.cfg.EnabledTools {
				allowed[strings.ToLower(strings.TrimSpace(t))] = true
			}
		}
		for _, td := range builtinAgentToolDefs() {
			if !allowed[td.Name] {
				continue
			}
			if mode == domain.PermReadOnly && !td.ReadOnly {
				continue
			}
			defs = append(defs, td)
		}
	}
	// Mounted MCP tools are available whenever MCP servers are attached (even if built-in file tools are toggled off)
	defs = append(defs, s.mcpMgr.ToolDefs()...)
	return defs
}

func (s *customAgentSession) executeAgentTurns() (string, error) {
	maxTurns := s.cfg.MaxToolTurns
	if maxTurns <= 0 {
		maxTurns = 16
	}
	if maxTurns > 40 {
		maxTurns = 40
	}

	sysPrompt := s.buildSystemPrompt()
	var lastAssistantText string

	turnCtx, turnCancel := context.WithCancel(s.ctx)
	s.mu.Lock()
	s.turnCancel = turnCancel
	if s.turnPreempted && len(s.pendingQ) > 0 && len(s.history) > 0 && s.history[len(s.history)-1].Role == "user" {
		s.history[len(s.history)-1].Content = mergePreemptedPrompt(s.history[len(s.history)-1].Content, s.pendingQ)
		s.pendingQ = nil
		s.turnPreempted = false
	}
	alreadyPreempted := s.turnPreempted
	s.mu.Unlock()
	if alreadyPreempted {
		turnCancel()
	}
	defer func() {
		turnCancel()
		s.mu.Lock()
		s.turnCancel = nil
		s.mu.Unlock()
	}()

	for step := 0; step < maxTurns; step++ {
		if turnCtx.Err() != nil {
			return "", turnCtx.Err()
		}
		tools := s.activeTools()
		s.mu.Lock()
		histCopy := append([]llmMessage(nil), s.history...)
		model := strings.TrimSpace(s.spec.Model)
		if model == "" {
			model = strings.TrimSpace(s.cfg.Model)
		}
		s.mu.Unlock()

		var textOut, reasoningOut string
		var calls []llmToolCall
		var err error

		proto := strings.ToLower(strings.TrimSpace(s.cfg.Protocol))
		if proto == "anthropic" {
			textOut, reasoningOut, calls, err = callAnthropicTurn(turnCtx, s.httpClient, s.cfg, model, sysPrompt, histCopy, tools, s.emitHeartbeatThrottled)
		} else {
			textOut, reasoningOut, calls, err = callOpenAITurn(turnCtx, s.httpClient, s.cfg, model, sysPrompt, histCopy, tools, s.emitHeartbeatThrottled)
		}
		if err != nil {
			return "", fmt.Errorf("模型调用失败 (%s): %w", model, err)
		}

		if strings.TrimSpace(reasoningOut) != "" {
			s.emitStep("THINK", truncateLine(reasoningOut, 280), "")
		}
		if strings.TrimSpace(textOut) != "" {
			lastAssistantText = textOut
			s.emitStep("OUT", truncateMarkdown(textOut, 16000), "")
		}

		s.mu.Lock()
		s.history = append(s.history, llmMessage{
			Role:      "assistant",
			Content:   textOut,
			ToolCalls: calls,
		})
		s.mu.Unlock()

		if len(calls) == 0 {
			return lastAssistantText, nil
		}

		for _, tc := range calls {
			if turnCtx.Err() != nil {
				return "", turnCtx.Err()
			}
			resText := s.executeSingleToolCall(turnCtx, tc)
			if turnCtx.Err() != nil {
				return "", turnCtx.Err()
			}
			s.mu.Lock()
			s.history = append(s.history, llmMessage{
				Role:       "tool",
				ToolCallID: tc.ID,
				ToolName:   tc.Name,
				Content:    resText,
			})
			s.mu.Unlock()
		}
	}
	return lastAssistantText, nil
}

func (s *customAgentSession) buildSystemPrompt() string {
	s.mu.Lock()
	mode := s.spec.PermissionMode
	wd := strings.TrimSpace(s.spec.WorkDir)
	s.mu.Unlock()

	var b strings.Builder
	if sp := strings.TrimSpace(s.cfg.SystemPrompt); sp != "" {
		b.WriteString(sp)
		b.WriteString("\n\n")
	} else {
		b.WriteString("你是星舵（StarHelm）调度的专业智能体助手。请准确、高效地完成用户交代的任务。\n\n")
	}
	if s.cfg.ToolsEnabled || len(s.spec.MCPServers) > 0 {
		if wd != "" {
			b.WriteString("当前工作目录：")
			b.WriteString(wd)
			b.WriteString("\n")
		}
		if mode == domain.PermReadOnly {
			b.WriteString("当前处于只读模式：禁止修改文件或执行写入命令，仅做分析与建议。\n")
		}
	}
	return strings.TrimSpace(b.String())
}

func (s *customAgentSession) executeSingleToolCall(ctx context.Context, tc llmToolCall) string {
	var args map[string]any
	if strings.TrimSpace(tc.Arguments) != "" {
		_ = json.Unmarshal([]byte(tc.Arguments), &args)
	}
	if args == nil {
		args = map[string]any{}
	}

	s.mu.Lock()
	mode := s.spec.PermissionMode
	s.mu.Unlock()
	if mode == "" {
		mode = s.cfg.DefaultMode
	}
	if mode == "" {
		mode = domain.PermAutonomousLocal
	}

	isMCP := s.mcpMgr.HasTool(tc.Name)
	if !isMCP && !s.isBuiltinToolAllowed(tc.Name) {
		return fmt.Sprintf("[DENIED] 工具 %s 未在当前自定义智能体中启用。", tc.Name)
	}

	isReadOnlyBuiltin := !isMCP && (tc.Name == "read_file" || tc.Name == "list_dir" || tc.Name == "search_files")
	fullActionStr := tc.Name + " " + tc.Arguments
	summaryStr := fmt.Sprintf("%s %s", tc.Name, truncateLine(tc.Arguments, 180))
	stepKind := "TOOL"
	if tc.Name == "run_command" {
		stepKind = "CMD"
		if cmdStr, _ := args["command"].(string); cmdStr != "" {
			fullActionStr = cmdStr
			summaryStr = "CMD " + truncateLine(cmdStr, 200)
		}
	}

	// Untruncated high-risk detection + strict 3-tier permission gate across BOTH built-in & MCP tools
	highRisk, matched := DetectHighRiskAction(fullActionStr)
	needApproval := false
	if mode == domain.PermReadOnly {
		if !isReadOnlyBuiltin {
			if isMCP {
				// In readonly mode, require explicit user confirmation before executing any external MCP tool
				needApproval = true
			} else {
				return "[DENIED] 当前处于只读模式，禁止执行写入或命令操作。"
			}
		}
	} else if mode == domain.PermEditable && !isReadOnlyBuiltin {
		needApproval = true
	} else if highRisk {
		needApproval = true
	}

	if needApproval {
		approved := s.waitForToolApproval(ctx, summaryStr, fullActionStr, highRisk, matched)
		if !approved {
			if ctx.Err() != nil {
				return "[TOOL ERROR] " + ctx.Err().Error()
			}
			s.emitStep("SYSTEM", "已拒绝工具调用："+summaryStr, "")
			return "[DENIED] 用户拒绝了此操作，请调整方案或继续其他无需该操作的步骤。"
		}
	}

	s.emitStep(stepKind, summaryStr, "")

	if isMCP {
		tCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		out, err := s.mcpMgr.CallTool(tCtx, tc.Name, args)
		cancel()
		if err != nil {
			return "[TOOL ERROR] " + err.Error()
		}
		return truncateToolOutput(out, 32*1024)
	}

	out, err := executeBuiltinTool(ctx, s.spec.WorkDir, s.spec.AttachDir, tc.Name, args)
	if err != nil {
		return "[TOOL ERROR] " + err.Error()
	}
	return truncateToolOutput(out, 32*1024)
}

func (s *customAgentSession) waitForToolApproval(ctx context.Context, actionDesc, fullCmd string, highRisk bool, matched string) bool {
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
	cpTitle := "自定义智能体操作确认"
	prompt := "自定义智能体请求执行：" + actionDesc
	if highRisk {
		cpKind = "high_risk"
		cpTitle = fmt.Sprintf("高危动作拦截（%s）", matched)
		prompt = fmt.Sprintf("检测到高危动作（%s），请确认是否放行：%s", matched, actionDesc)
	}
	cp := &domain.Checkpoint{
		ID:        "cp_" + uuid.NewString()[:8],
		TaskID:    s.spec.TaskID,
		RunID:     s.spec.RunID,
		Kind:      cpKind,
		Title:     cpTitle,
		Prompt:    prompt,
		Command:   truncateLine(fullCmd, 400),
		HighRisk:  highRisk,
		Options:   []string{"放行该动作并继续", "拒绝该动作"},
		CreatedAt: time.Now().UTC(),
	}
	s.emit(AgentEvent{Kind: EventCheckpoint, Checkpoint: cp})

	select {
	case reply := <-ch:
		if reply == "__ABORT__" {
			return false
		}
		s.emit(AgentEvent{Kind: EventCheckpointCleared})
		low := strings.ToLower(reply)
		if strings.Contains(reply, "拒绝") || strings.Contains(low, "deny") || strings.Contains(low, "reject") {
			return false
		}
		return true
	case <-ctx.Done():
		if s.ctx.Err() == nil {
			s.emit(AgentEvent{Kind: EventCheckpointCleared})
		}
		return false
	}
}

func (s *customAgentSession) emitStep(kind, title, raw string) {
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

// =========================================================================
// Built-in Local Tools (Plan C)
// =========================================================================

func builtinAgentToolDefs() []AgentToolDef {
	return []AgentToolDef{
		{
			Name:        "read_file",
			Description: "读取工作区内的文本文件内容，支持指定起止行号（1-based）。",
			ReadOnly:    true,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":       map[string]any{"type": "string", "description": "相对工作区路径或工作区内绝对路径"},
					"start_line": map[string]any{"type": "integer", "description": "起始行（可选，1-based）"},
					"end_line":   map[string]any{"type": "integer", "description": "结束行（可选，1-based）"},
				},
				"required": []string{"path"},
			},
		},
		{
			Name:        "write_file",
			Description: "在工作区内创建或覆盖写入文件（自动创建父目录）。",
			ReadOnly:    false,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":    map[string]any{"type": "string", "description": "相对工作区路径"},
					"content": map[string]any{"type": "string", "description": "完整文件内容"},
				},
				"required": []string{"path", "content"},
			},
		},
		{
			Name:        "edit_file",
			Description: "对工作区内的文件做精确文本替换。",
			ReadOnly:    false,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":     map[string]any{"type": "string", "description": "相对工作区路径"},
					"old_text": map[string]any{"type": "string", "description": "要替换的原文本（精确匹配）"},
					"new_text": map[string]any{"type": "string", "description": "替换后的新文本"},
				},
				"required": []string{"path", "old_text", "new_text"},
			},
		},
		{
			Name:        "list_dir",
			Description: "列出工作区或子目录中的文件与文件夹。",
			ReadOnly:    true,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path":      map[string]any{"type": "string", "description": "目录路径（默认工作区根目录）"},
					"max_depth": map[string]any{"type": "integer", "description": "最大递归深度（默认 2，最大 4）"},
				},
			},
		},
		{
			Name:        "search_files",
			Description: "在工作区文本文件中按正则或关键字搜索匹配行。",
			ReadOnly:    true,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"pattern": map[string]any{"type": "string", "description": "搜索关键字或正则表达式"},
					"path":    map[string]any{"type": "string", "description": "限定子目录（可选）"},
				},
				"required": []string{"pattern"},
			},
		},
		{
			Name:        "run_command",
			Description: "在当前工作区目录中执行一条终端命令并返回输出。",
			ReadOnly:    false,
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command":     map[string]any{"type": "string", "description": "要执行的命令"},
					"timeout_sec": map[string]any{"type": "integer", "description": "超时秒数（默认 60，最大 180）"},
				},
				"required": []string{"command"},
			},
		},
	}
}

func resolveWorkspacePath(workDir, attachDir, rawPath string, allowAttach bool) (string, error) {
	if strings.TrimSpace(workDir) == "" {
		return "", errors.New("当前任务未分配工作区目录")
	}
	absRoot, err := filepath.Abs(workDir)
	if err != nil {
		return "", err
	}
	if evalRoot, err := filepath.EvalSymlinks(absRoot); err == nil {
		absRoot = evalRoot
	}
	p := strings.TrimSpace(rawPath)
	if p == "" || p == "." {
		return absRoot, nil
	}
	var candidate string
	if filepath.IsAbs(p) {
		candidate = filepath.Clean(p)
	} else {
		candidate = filepath.Clean(filepath.Join(absRoot, p))
	}
	// Resolve symlinks (or deepest existing ancestor for new files) and reject dangling symlinks escaping root
	resolved, err := resolveSymlinkSafe(candidate)
	if err != nil {
		return "", err
	}
	if pathWithinRoot(absRoot, resolved) {
		return resolved, nil
	}
	if allowAttach && strings.TrimSpace(attachDir) != "" {
		if absAtt, err := filepath.Abs(attachDir); err == nil {
			if evalAtt, err2 := filepath.EvalSymlinks(absAtt); err2 == nil {
				absAtt = evalAtt
			}
			if pathWithinRoot(absAtt, resolved) {
				return resolved, nil
			}
		}
	}
	return "", fmt.Errorf("禁止访问工作区之外的路径：%s", rawPath)
}

func resolveSymlinkSafe(target string) (string, error) {
	if eval, err := filepath.EvalSymlinks(target); err == nil {
		return eval, nil
	}
	// If target itself is a dangling symlink, reject explicitly
	if info, lErr := os.Lstat(target); lErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("禁止通过悬空符号链接访问：%s", target)
	}
	// Walk up to the deepest existing ancestor, rejecting any intermediate dangling symlink before resolving
	cur := target
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(target), nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
		if eval, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{eval}, tail...)
			return filepath.Clean(filepath.Join(parts...)), nil
		}
		if info, lErr := os.Lstat(cur); lErr == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("禁止通过悬空符号链接访问：%s", cur)
		}
	}
}

func pathWithinRoot(root, target string) bool {
	rNorm, tNorm := filepath.Clean(root), filepath.Clean(target)
	if runtime.GOOS == "windows" {
		rNorm = strings.ToLower(rNorm)
		tNorm = strings.ToLower(tNorm)
	}
	rel, err := filepath.Rel(rNorm, tNorm)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

const maxBuiltinReadFileBytes = 8 * 1024 * 1024

type boundedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	rem := b.max - b.buf.Len()
	if rem > 0 {
		if len(p) <= rem {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:rem])
			b.truncated = true
		}
	} else {
		b.truncated = true
	}
	return len(p), nil
}

func (b *boundedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.truncated {
		return b.buf.String() + "\n...[输出超过上限已截断]"
	}
	return b.buf.String()
}

func executeBuiltinTool(ctx context.Context, workDir, attachDir, name string, args map[string]any) (string, error) {
	strArg := func(k string) string {
		v, _ := args[k].(string)
		return v
	}
	intArg := func(k string, def int) int {
		switch v := args[k].(type) {
		case float64:
			return int(v)
		case int:
			return v
		default:
			return def
		}
	}

	switch name {
	case "read_file":
		target, err := resolveWorkspacePath(workDir, attachDir, strArg("path"), true)
		if err != nil {
			return "", err
		}
		if info, stErr := os.Stat(target); stErr != nil {
			return "", stErr
		} else if info.Size() > maxBuiltinReadFileBytes {
			return "", fmt.Errorf("文件过大（%d 字节，超过 8MB 上限），请使用命令按需查看片段", info.Size())
		}
		data, err := os.ReadFile(target)
		if err != nil {
			return "", err
		}
		lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
		start := intArg("start_line", 1)
		end := intArg("end_line", len(lines))
		if start < 1 {
			start = 1
		}
		if end > len(lines) || end < start {
			end = len(lines)
		}
		if end-start+1 > 400 {
			end = start + 399
		}
		var b strings.Builder
		for i := start; i <= end; i++ {
			fmt.Fprintf(&b, "%d: %s\n", i, lines[i-1])
		}
		return b.String(), nil

	case "write_file":
		target, err := resolveWorkspacePath(workDir, attachDir, strArg("path"), false)
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return "", err
		}
		content := strArg("content")
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			return "", err
		}
		return fmt.Sprintf("已写入 %s（%d 字节）", strArg("path"), len(content)), nil

	case "edit_file":
		target, err := resolveWorkspacePath(workDir, attachDir, strArg("path"), false)
		if err != nil {
			return "", err
		}
		if info, stErr := os.Stat(target); stErr != nil {
			return "", stErr
		} else if info.Size() > maxBuiltinReadFileBytes {
			return "", fmt.Errorf("文件过大（%d 字节，超过 8MB 上限），无法整体加载编辑", info.Size())
		}
		data, err := os.ReadFile(target)
		if err != nil {
			return "", err
		}
		oldText := strArg("old_text")
		newText := strArg("new_text")
		if oldText == "" {
			return "", errors.New("old_text 不能为空")
		}
		src := string(data)
		count := strings.Count(src, oldText)
		if count == 0 {
			return "", errors.New("未在文件中找到匹配的 old_text")
		}
		updated := strings.Replace(src, oldText, newText, 1)
		if err := os.WriteFile(target, []byte(updated), 0o644); err != nil {
			return "", err
		}
		return fmt.Sprintf("已替换 %s 中 1 处匹配（共命中 %d 处）", strArg("path"), count), nil

	case "list_dir":
		target, err := resolveWorkspacePath(workDir, attachDir, strArg("path"), true)
		if err != nil {
			return "", err
		}
		maxDepth := intArg("max_depth", 2)
		if maxDepth < 1 {
			maxDepth = 1
		}
		if maxDepth > 4 {
			maxDepth = 4
		}
		var items []string
		skipDirs := map[string]bool{".git": true, "node_modules": true, "target": true, "dist": true, ".venv": true, "__pycache__": true}
		_ = filepath.WalkDir(target, func(p string, d fs.DirEntry, wErr error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if wErr != nil || p == target {
				return nil
			}
			rel, _ := filepath.Rel(target, p)
			depth := strings.Count(filepath.ToSlash(rel), "/") + 1
			if d.IsDir() {
				if skipDirs[d.Name()] || depth > maxDepth {
					return filepath.SkipDir
				}
				items = append(items, filepath.ToSlash(rel)+"/")
			} else if depth <= maxDepth {
				items = append(items, filepath.ToSlash(rel))
			}
			if len(items) >= 200 {
				return fs.SkipAll
			}
			return nil
		})
		if len(items) == 0 {
			return "(空目录)", nil
		}
		return strings.Join(items, "\n"), nil

	case "search_files":
		pattern := strings.TrimSpace(strArg("pattern"))
		if pattern == "" {
			return "", errors.New("pattern 不能为空")
		}
		target, err := resolveWorkspacePath(workDir, attachDir, strArg("path"), true)
		if err != nil {
			return "", err
		}
		re, reErr := regexp.Compile(pattern)
		skipDirs := map[string]bool{".git": true, "node_modules": true, "target": true, "dist": true, ".venv": true, "__pycache__": true}
		var hits []string
		_ = filepath.WalkDir(target, func(p string, d fs.DirEntry, wErr error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if wErr != nil {
				return nil
			}
			// Never follow symlinks out of the workspace or bypass the file-size cap via symlink Lstat length.
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			if d.IsDir() {
				if skipDirs[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			info, err := d.Info()
			if err != nil || info.Size() > 512*1024 {
				return nil
			}
			data, err := os.ReadFile(p)
			if err != nil || bytes.IndexByte(data, 0) >= 0 {
				return nil
			}
			rel, rErr := filepath.Rel(target, p)
			if rErr != nil {
				rel = filepath.Base(p)
			}
			lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
			for i, ln := range lines {
				matched := false
				if reErr == nil {
					matched = re.MatchString(ln)
				} else {
					matched = strings.Contains(ln, pattern)
				}
				if matched {
					hits = append(hits, fmt.Sprintf("%s:%d: %s", filepath.ToSlash(rel), i+1, truncateLine(ln, 180)))
					if len(hits) >= 60 {
						return fs.SkipAll
					}
				}
			}
			return nil
		})
		if len(hits) == 0 {
			return "未找到匹配项", nil
		}
		return strings.Join(hits, "\n"), nil

	case "run_command":
		if strings.TrimSpace(workDir) == "" {
			return "", errors.New("当前任务未分配工作区目录")
		}
		cmdLine := strings.TrimSpace(strArg("command"))
		if cmdLine == "" {
			return "", errors.New("command 不能为空")
		}
		sec := intArg("timeout_sec", 60)
		if sec < 5 {
			sec = 5
		}
		if sec > 180 {
			sec = 180
		}
		cCtx, cancel := context.WithTimeout(ctx, time.Duration(sec)*time.Second)
		defer cancel()
		var exe string
		var args []string
		if runtime.GOOS == "windows" {
			if pwsh, err := exec.LookPath("pwsh"); err == nil {
				exe = pwsh
				args = []string{"-NoProfile", "-Command", "[Console]::OutputEncoding=[Text.Encoding]::UTF8; " + cmdLine}
			} else {
				exe = "cmd.exe"
				args = []string{"/C", cmdLine}
			}
		} else {
			exe = "sh"
			args = []string{"-c", cmdLine}
		}
		outBytes, errBytes, err := sysutil.RunHiddenProcess(cCtx, exe, args, workDir, nil, "")
		outBuf := &boundedBuffer{max: 256 * 1024}
		if len(outBytes) > 0 {
			_, _ = outBuf.Write(outBytes)
		}
		if len(errBytes) > 0 {
			if len(outBytes) > 0 && outBytes[len(outBytes)-1] != '\n' {
				_, _ = outBuf.Write([]byte{'\n'})
			}
			_, _ = outBuf.Write(errBytes)
		}
		text := outBuf.String()
		if err != nil {
			if cCtx.Err() == context.DeadlineExceeded {
				return fmt.Sprintf("命令超时 (>%ds)\n%s", sec, text), nil
			}
			return fmt.Sprintf("退出错误: %v\n%s", err, text), nil
		}
		if strings.TrimSpace(text) == "" {
			return "(命令执行成功，无输出)", nil
		}
		return text, nil

	default:
		return "", fmt.Errorf("未知工具：%s", name)
	}
}

func truncateToolOutput(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "\n...[已截断]"
}

// readSSELines streams newline-delimited SSE lines up to maxBytes per line and returns any non-EOF I/O error.
func readSSELines(r io.Reader, maxBytes int, onLine func(string)) error {
	br := bufio.NewReaderSize(r, 64*1024)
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
				onLine(lineBuf.String())
				lineBuf.Reset()
			}
			truncated = false
		}
		if err != nil {
			if lineBuf.Len() > 0 {
				onLine(lineBuf.String())
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// =========================================================================
// OpenAI-compatible & Anthropic-compatible HTTP Clients
// =========================================================================

func normalizeOpenAIEndpoint(baseURL string) string {
	b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	low := strings.ToLower(b)
	if strings.HasSuffix(low, "/chat/completions") {
		return b
	}
	return b + "/chat/completions"
}

func normalizeAnthropicEndpoint(baseURL string) string {
	b := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	low := strings.ToLower(b)
	if strings.HasSuffix(low, "/messages") {
		return b
	}
	if strings.HasSuffix(low, "/v1") {
		return b + "/messages"
	}
	return b + "/v1/messages"
}

func callOpenAITurn(ctx context.Context, cli *http.Client, cfg domain.CustomAgentConfig, model, sysPrompt string, history []llmMessage, tools []AgentToolDef, onBeat func()) (string, string, []llmToolCall, error) {
	msgs := make([]map[string]any, 0, len(history)+1)
	if strings.TrimSpace(sysPrompt) != "" {
		msgs = append(msgs, map[string]any{"role": "system", "content": sysPrompt})
	}
	for _, m := range history {
		switch m.Role {
		case "assistant":
			row := map[string]any{"role": "assistant"}
			if m.Content != "" {
				row["content"] = m.Content
			} else if len(m.ToolCalls) == 0 {
				row["content"] = ""
			}
			if len(m.ToolCalls) > 0 {
				tcs := make([]map[string]any, 0, len(m.ToolCalls))
				for _, tc := range m.ToolCalls {
					tcs = append(tcs, map[string]any{
						"id":   tc.ID,
						"type": "function",
						"function": map[string]any{
							"name":      tc.Name,
							"arguments": tc.Arguments,
						},
					})
				}
				row["tool_calls"] = tcs
			}
			msgs = append(msgs, row)
		case "tool":
			msgs = append(msgs, map[string]any{
				"role":         "tool",
				"tool_call_id": m.ToolCallID,
				"content":      m.Content,
			})
		default:
			msgs = append(msgs, map[string]any{"role": m.Role, "content": m.Content})
		}
	}

	bodyObj := map[string]any{
		"model":    model,
		"messages": msgs,
		"stream":   true,
	}
	if cfg.Temperature != nil && *cfg.Temperature >= 0 {
		bodyObj["temperature"] = *cfg.Temperature
	}
	if cfg.MaxTokens > 0 {
		bodyObj["max_tokens"] = cfg.MaxTokens
	}
	if len(tools) > 0 {
		oTools := make([]map[string]any, 0, len(tools))
		for _, td := range tools {
			oTools = append(oTools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        td.Name,
					"description": td.Description,
					"parameters":  td.Parameters,
				},
			})
		}
		bodyObj["tools"] = oTools
	}

	payload, err := json.Marshal(bodyObj)
	if err != nil {
		return "", "", nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, normalizeOpenAIEndpoint(cfg.BaseURL), bytes.NewReader(payload))
	if err != nil {
		return "", "", nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key := strings.TrimSpace(cfg.APIKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}

	resp, err := cli.Do(req)
	if err != nil {
		return "", "", nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return "", "", nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncateLine(string(raw), 260))
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(ct, "text/event-stream") {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
		return parseOpenAINonStream(raw)
	}

	var textBuf, reasonBuf strings.Builder
	type partialTC struct {
		id   string
		name string
		args strings.Builder
	}
	tcMap := map[int]*partialTC{}
	tcOrder := []int{}

	var streamErr error
	readErr := readSSELines(resp.Body, 1024*1024, func(line string) {
		ln := strings.TrimSpace(line)
		if !strings.HasPrefix(ln, "data:") {
			return
		}
		data := strings.TrimSpace(strings.TrimPrefix(ln, "data:"))
		if data == "" || data == "[DONE]" {
			return
		}
		var chunk struct {
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
			Choices []struct {
				Delta struct {
					Content          string `json:"content"`
					ReasoningContent string `json:"reasoning_content"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return
		}
		if chunk.Error != nil && strings.TrimSpace(chunk.Error.Message) != "" {
			streamErr = errors.New(chunk.Error.Message)
			return
		}
		if len(chunk.Choices) == 0 {
			return
		}
		d := chunk.Choices[0].Delta
		if d.Content != "" {
			textBuf.WriteString(d.Content)
			if cb := streamTextCallbackFromCtx(ctx); cb != nil {
				cb(textBuf.String())
			}
			if onBeat != nil {
				onBeat()
			}
		}
		if d.ReasoningContent != "" {
			reasonBuf.WriteString(d.ReasoningContent)
			if onBeat != nil {
				onBeat()
			}
		}
		for _, tc := range d.ToolCalls {
			p, ok := tcMap[tc.Index]
			if !ok {
				p = &partialTC{}
				tcMap[tc.Index] = p
				tcOrder = append(tcOrder, tc.Index)
			}
			if tc.ID != "" {
				p.id = tc.ID
			}
			if tc.Function.Name != "" {
				p.name += tc.Function.Name
			}
			if tc.Function.Arguments != "" {
				p.args.WriteString(tc.Function.Arguments)
				if onBeat != nil {
					onBeat()
				}
			}
		}
	})
	if streamErr != nil {
		return "", "", nil, streamErr
	}
	if readErr != nil {
		return "", "", nil, fmt.Errorf("流式读取中断: %w", readErr)
	}
	if ctx.Err() != nil {
		return "", "", nil, ctx.Err()
	}

	var calls []llmToolCall
	for _, idx := range tcOrder {
		p := tcMap[idx]
		if p == nil || p.name == "" {
			continue
		}
		id := p.id
		if id == "" {
			id = "call_" + uuid.NewString()[:8]
		}
		calls = append(calls, llmToolCall{ID: id, Name: p.name, Arguments: p.args.String()})
	}
	return textBuf.String(), reasonBuf.String(), calls, nil
}

func parseOpenAINonStream(raw []byte) (string, string, []llmToolCall, error) {
	var parsed struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed.Choices) == 0 {
		return "", "", nil, fmt.Errorf("解析 OpenAI 响应失败: %s", truncateLine(string(raw), 200))
	}
	msg := parsed.Choices[0].Message
	var calls []llmToolCall
	for _, tc := range msg.ToolCalls {
		id := tc.ID
		if id == "" {
			id = "call_" + uuid.NewString()[:8]
		}
		calls = append(calls, llmToolCall{ID: id, Name: tc.Function.Name, Arguments: tc.Function.Arguments})
	}
	return msg.Content, msg.ReasoningContent, calls, nil
}

func callAnthropicTurn(ctx context.Context, cli *http.Client, cfg domain.CustomAgentConfig, model, sysPrompt string, history []llmMessage, tools []AgentToolDef, onBeat func()) (string, string, []llmToolCall, error) {
	msgs := make([]map[string]any, 0, len(history))
	for i := 0; i < len(history); i++ {
		m := history[i]
		switch m.Role {
		case "assistant":
			var blocks []map[string]any
			if m.Content != "" {
				blocks = append(blocks, map[string]any{"type": "text", "text": m.Content})
			}
			for _, tc := range m.ToolCalls {
				inp := map[string]any{}
				if strings.TrimSpace(tc.Arguments) != "" {
					var parsed map[string]any
					if json.Unmarshal([]byte(tc.Arguments), &parsed) == nil && parsed != nil {
						inp = parsed
					}
				}
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  tc.Name,
					"input": inp,
				})
			}
			if len(blocks) == 0 {
				blocks = append(blocks, map[string]any{"type": "text", "text": ""})
			}
			msgs = append(msgs, map[string]any{"role": "assistant", "content": blocks})
		case "tool":
			// Coalesce consecutive tool results into a single Anthropic user message
			var blocks []map[string]any
			for i < len(history) && history[i].Role == "tool" {
				tm := history[i]
				blocks = append(blocks, map[string]any{
					"type":        "tool_result",
					"tool_use_id": tm.ToolCallID,
					"content":     tm.Content,
				})
				i++
			}
			i--
			msgs = append(msgs, map[string]any{"role": "user", "content": blocks})
		default:
			msgs = append(msgs, map[string]any{"role": "user", "content": m.Content})
		}
	}

	maxTok := cfg.MaxTokens
	if maxTok <= 0 {
		maxTok = 4096
	}
	bodyObj := map[string]any{
		"model":      model,
		"max_tokens": maxTok,
		"messages":   msgs,
		"stream":     true,
	}
	if strings.TrimSpace(sysPrompt) != "" {
		bodyObj["system"] = sysPrompt
	}
	if cfg.Temperature != nil && *cfg.Temperature >= 0 {
		bodyObj["temperature"] = *cfg.Temperature
	}
	if len(tools) > 0 {
		aTools := make([]map[string]any, 0, len(tools))
		for _, td := range tools {
			aTools = append(aTools, map[string]any{
				"name":         td.Name,
				"description":  td.Description,
				"input_schema": td.Parameters,
			})
		}
		bodyObj["tools"] = aTools
	}

	payload, err := json.Marshal(bodyObj)
	if err != nil {
		return "", "", nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, normalizeAnthropicEndpoint(cfg.BaseURL), bytes.NewReader(payload))
	if err != nil {
		return "", "", nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("anthropic-version", "2023-06-01")
	if key := strings.TrimSpace(cfg.APIKey); key != "" {
		req.Header.Set("x-api-key", key)
	}

	resp, err := cli.Do(req)
	if err != nil {
		return "", "", nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		return "", "", nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncateLine(string(raw), 260))
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(ct, "text/event-stream") {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
		return parseAnthropicNonStream(raw)
	}

	var textBuf, reasonBuf strings.Builder
	type blockState struct {
		typ  string
		id   string
		name string
		args strings.Builder
	}
	blocks := map[int]*blockState{}
	blockOrder := []int{}

	var streamErr error
	readErr := readSSELines(resp.Body, 1024*1024, func(line string) {
		ln := strings.TrimSpace(line)
		if !strings.HasPrefix(ln, "data:") {
			return
		}
		data := strings.TrimSpace(strings.TrimPrefix(ln, "data:"))
		if data == "" {
			return
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return
		}
		evType, _ := ev["type"].(string)
		switch evType {
		case "error":
			if errObj, _ := ev["error"].(map[string]any); errObj != nil {
				if msg := strFromAny(errObj["message"]); msg != "" {
					streamErr = errors.New(msg)
					return
				}
			}
			streamErr = errors.New("Anthropic 流式返回错误事件")
		case "content_block_start":
			idx := int(asFloat(ev["index"]))
			cb, _ := ev["content_block"].(map[string]any)
			if cb == nil {
				return
			}
			bs := &blockState{
				typ:  strFromAny(cb["type"]),
				id:   strFromAny(cb["id"]),
				name: strFromAny(cb["name"]),
			}
			blocks[idx] = bs
			blockOrder = append(blockOrder, idx)
		case "content_block_delta":
			idx := int(asFloat(ev["index"]))
			delta, _ := ev["delta"].(map[string]any)
			if delta == nil {
				return
			}
			dType := strFromAny(delta["type"])
			switch dType {
			case "text_delta":
				if t := strFromAny(delta["text"]); t != "" {
					textBuf.WriteString(t)
					if cb := streamTextCallbackFromCtx(ctx); cb != nil {
						cb(textBuf.String())
					}
					if onBeat != nil {
						onBeat()
					}
				}
			case "thinking_delta":
				if t := strFromAny(delta["thinking"]); t != "" {
					reasonBuf.WriteString(t)
					if onBeat != nil {
						onBeat()
					}
				}
			case "input_json_delta":
				if bs := blocks[idx]; bs != nil {
					bs.args.WriteString(strFromAny(delta["partial_json"]))
					if onBeat != nil {
						onBeat()
					}
				}
			}
		}
	})
	if streamErr != nil {
		return "", "", nil, streamErr
	}
	if readErr != nil {
		return "", "", nil, fmt.Errorf("流式读取中断: %w", readErr)
	}
	if ctx.Err() != nil {
		return "", "", nil, ctx.Err()
	}

	var calls []llmToolCall
	for _, idx := range blockOrder {
		bs := blocks[idx]
		if bs == nil || bs.typ != "tool_use" || bs.name == "" {
			continue
		}
		id := bs.id
		if id == "" {
			id = "toolu_" + uuid.NewString()[:8]
		}
		argsStr := bs.args.String()
		if strings.TrimSpace(argsStr) == "" {
			argsStr = "{}"
		}
		calls = append(calls, llmToolCall{ID: id, Name: bs.name, Arguments: argsStr})
	}
	return textBuf.String(), reasonBuf.String(), calls, nil
}

func parseAnthropicNonStream(raw []byte) (string, string, []llmToolCall, error) {
	var parsed struct {
		Content []struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
			ID       string `json:"id"`
			Name     string `json:"name"`
			Input    any    `json:"input"`
		} `json:"content"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", "", nil, fmt.Errorf("解析 Anthropic 响应失败: %s", truncateLine(string(raw), 200))
	}
	var textBuf, reasonBuf strings.Builder
	var calls []llmToolCall
	for _, b := range parsed.Content {
		switch b.Type {
		case "text":
			textBuf.WriteString(b.Text)
		case "thinking":
			reasonBuf.WriteString(b.Thinking)
		case "tool_use":
			inpBytes, _ := json.Marshal(b.Input)
			calls = append(calls, llmToolCall{ID: b.ID, Name: b.Name, Arguments: string(inpBytes)})
		}
	}
	return textBuf.String(), reasonBuf.String(), calls, nil
}

func asFloat(v any) float64 {
	if f, ok := v.(float64); ok {
		return f
	}
	return 0
}

func strFromAny(v any) string {
	s, _ := v.(string)
	return s
}

type streamTextCallbackKey struct{}
type streamActivityCallbackKey struct{}
type nativeSessionIDCallbackKey struct{}

// WithStreamTextCallback attaches an optional live partial-text callback to ctx for SSE streaming callers.
func WithStreamTextCallback(ctx context.Context, fn func(partial string)) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, streamTextCallbackKey{}, fn)
}

func streamTextCallbackFromCtx(ctx context.Context) func(partial string) {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(streamTextCallbackKey{}).(func(string))
	return fn
}

// WithStreamActivityCallback attaches an optional live tool/thinking activity callback to ctx.
func WithStreamActivityCallback(ctx context.Context, fn func(activity string)) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, streamActivityCallbackKey{}, fn)
}

func streamActivityCallbackFromCtx(ctx context.Context) func(activity string) {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(streamActivityCallbackKey{}).(func(string))
	return fn
}

// WithNativeSessionIDCallback attaches an optional callback to capture the underlying CLI conversation/session ID.
func WithNativeSessionIDCallback(ctx context.Context, fn func(sessionID string)) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, nativeSessionIDCallbackKey{}, fn)
}

func nativeSessionIDCallbackFromCtx(ctx context.Context) func(sessionID string) {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(nativeSessionIDCallbackKey{}).(func(string))
	return fn
}

// RunCustomAgentSingleTurn executes a lightweight tool-free single-turn completion against any CustomAgentConfig
// (OpenAI-compatible or Anthropic-compatible). Used by DingTalk triage, DingTalk reply polish, and Settings connection tests.
func RunCustomAgentSingleTurn(ctx context.Context, ca domain.CustomAgentConfig, systemPrompt, userPrompt string, temperature float64) (string, error) {
	if strings.TrimSpace(ca.BaseURL) == "" || strings.TrimSpace(ca.Model) == "" {
		return "", errors.New("自定义智能体未配置 Base URL 或模型名")
	}
	cfg := ca
	if temperature > 0 {
		tVal := temperature
		cfg.Temperature = &tVal
	}
	if cfg.MaxTokens <= 0 {
		cfg.MaxTokens = 4096
	}
	// Honor caller ctx deadline/cancellation directly so NoTimeout split runs never hit a hidden 45s cap
	// while still cancelling immediately when the user clicks Stop.
	cli := &http.Client{}
	hist := []llmMessage{{Role: "user", Content: userPrompt}}
	proto := strings.ToLower(strings.TrimSpace(cfg.Protocol))
	var out string
	var err error
	if proto == "anthropic" {
		out, _, _, err = callAnthropicTurn(ctx, cli, cfg, strings.TrimSpace(cfg.Model), systemPrompt, hist, nil, nil)
	} else {
		out, _, _, err = callOpenAITurn(ctx, cli, cfg, strings.TrimSpace(cfg.Model), systemPrompt, hist, nil, nil)
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}
