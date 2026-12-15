package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"starhelm/internal/domain"
)

// CursorRunner executes tasks via the official Cursor CLI (`cursor-agent` / `agent`),
// supporting default Headless stream-json mode (with --resume & 3-tier permissions)
// and optional official ACP mode (`agent acp`).
type CursorRunner struct{}

func (c *CursorRunner) StationID() domain.StationID { return domain.StationCursor }

func (c *CursorRunner) Start(ctx context.Context, spec RunSpec, emit func(AgentEvent)) (SessionHandle, error) {
	if strings.TrimSpace(spec.ExecutablePath) == "" {
		return nil, errors.New("Cursor CLI 未就绪，请先安装 cursor-agent 并执行 cursor-agent login")
	}
	if ShouldUseNativePTY(domain.StationCursor, spec.StationOverride.LaunchMode) {
		return startPTYSession(spec, emit)
	}

	if strings.EqualFold(strings.TrimSpace(spec.StationOverride.LaunchMode), "acp") {
		return startACPSession(spec, func(cCtx context.Context, sp RunSpec) *exec.Cmd {
			args := []string{"acp"}
			if strings.TrimSpace(sp.CustomArgs) != "" {
				args = append(args, splitCustomArgs(sp.CustomArgs)...)
			}
			return BuildCursorCommand(cCtx, sp.ExecutablePath, args...)
		}, emit)
	}

	sess := &streamSession{
		spec:             spec,
		emit:             emit,
		detachable:       true,
		running:          true,
		sessionID:        spec.ResumeSessionID,
		buildCmd:         buildCursorHeadlessCmd,
		customLineParser: parseCursorStreamLine,
	}
	prompt := spec.Prompt
	if spec.ResumeSessionID != "" && strings.TrimSpace(spec.ResumePrompt) != "" {
		prompt = spec.ResumePrompt
	}
	go sess.runTurn(context.Background(), prompt, spec.ResumeSessionID)
	return sess, nil
}

// BuildCursorCommand creates an exec.Cmd for Cursor CLI; when exePath points to Windows cursor-agent's
// native `index.js`, it invokes the bundled sibling `node.exe` directly to skip PowerShell launcher overhead.
func BuildCursorCommand(ctx context.Context, exePath string, args ...string) *exec.Cmd {
	exePath = strings.TrimSpace(exePath)
	if strings.HasSuffix(strings.ToLower(exePath), ".js") {
		nodeBin := "node"
		if runtime.GOOS == "windows" {
			nodeBin = "node.exe"
		}
		nodeExe := filepath.Join(filepath.Dir(exePath), nodeBin)
		if _, err := os.Stat(nodeExe); err != nil {
			if found, err2 := exec.LookPath("node"); err2 == nil {
				nodeExe = found
			}
		}
		fullArgs := append([]string{exePath}, args...)
		cmd := exec.CommandContext(ctx, nodeExe, fullArgs...)
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			cmd.Env = append(os.Environ(), "NODE_COMPILE_CACHE="+filepath.Join(local, "cursor-compile-cache"))
		}
		return cmd
	}
	return exec.CommandContext(ctx, exePath, args...)
}

func buildCursorHeadlessCmd(ctx context.Context, spec RunSpec, resumeID string) *exec.Cmd {
	args := BuildCursorHeadlessArgs(spec, resumeID)
	return BuildCursorCommand(ctx, spec.ExecutablePath, args...)
}

// BuildCursorHeadlessArgs constructs official Cursor CLI headless stream-json arguments.
func BuildCursorHeadlessArgs(spec RunSpec, resumeID string) []string {
	args := []string{"-p", "--output-format", "stream-json", "--stream-partial-output"}
	if wd := strings.TrimSpace(spec.WorkDir); wd != "" {
		args = append(args, "--workspace", wd)
	}
	if strings.TrimSpace(resumeID) != "" {
		args = append(args, "--resume", strings.TrimSpace(resumeID))
	}
	if m := strings.TrimSpace(spec.Model); m != "" {
		args = append(args, "--model", m)
	}
	if dirHasFiles(spec.AttachDir) {
		args = append(args, "--add-dir", spec.AttachDir)
	}

	mode := spec.PermissionMode
	if mode == "" {
		mode = domain.PermAutonomousLocal
	}
	switch mode {
	case domain.PermReadOnly:
		args = append(args, "--mode", "ask", "--approve-mcps", "--trust")
	case domain.PermEditable:
		args = append(args, "--force", "--approve-mcps", "--trust")
	default: // PermAutonomousLocal
		args = append(args, "--force", "--approve-mcps", "--trust")
	}
	if sb := strings.ToLower(strings.TrimSpace(spec.Sandbox)); sb == "on" {
		args = append(args, "--sandbox", "enabled")
	} else if sb == "off" {
		args = append(args, "--sandbox", "disabled")
	}
	if strings.TrimSpace(spec.CustomArgs) != "" {
		args = append(args, splitCustomArgs(spec.CustomArgs)...)
	}
	return args
}

// parseCursorStreamLine handles Cursor CLI NDJSON stream-json events.
func parseCursorStreamLine(s *streamSession, line string) bool {
	var obj map[string]any
	if err := json.Unmarshal([]byte(line), &obj); err != nil {
		return false
	}
	typ, _ := obj["type"].(string)
	if typ == "" {
		return false
	}
	for _, k := range []string{"session_id", "sessionId", "chat_id", "chatId"} {
		if sid, ok := obj[k].(string); ok && strings.TrimSpace(sid) != "" {
			s.mu.Lock()
			changed := s.sessionID != sid
			s.sessionID = sid
			s.mu.Unlock()
			if changed {
				s.emit(AgentEvent{Kind: EventSessionID, SessionID: sid})
			}
		}
	}

	switch typ {
	case "system":
		sub, _ := obj["subtype"].(string)
		model, _ := obj["model"].(string)
		if sub == "init" {
			s.emitStep("TOOL", fmt.Sprintf("Cursor 会话已初始化（模型=%s）", model), "", line)
			return true
		}
		return true

	case "thinking":
		sub, _ := obj["subtype"].(string)
		if sub == "delta" {
			s.emit(AgentEvent{Kind: EventHeartbeat})
			return true
		}
		if txt, _ := obj["text"].(string); strings.TrimSpace(txt) != "" {
			s.emitStep("THINK", truncateLine(txt, 260), "", line)
		}
		return true

	case "tool_call":
		sub, _ := obj["subtype"].(string)
		tc, _ := obj["tool_call"].(map[string]any)
		toolName, toolSummary := describeCursorToolCall(tc)
		if sub == "started" && toolSummary != "" {
			if hit, matched := DetectHighRiskAction(toolSummary); hit {
				s.interceptHighRisk(matched, toolSummary)
			}
			kind := "TOOL"
			if strings.Contains(strings.ToLower(toolName), "shell") || strings.Contains(strings.ToLower(toolName), "bash") {
				kind = "CMD"
			}
			s.emitStep(kind, truncateLine(toolSummary, 220), "", line)
		} else {
			s.emit(AgentEvent{Kind: EventHeartbeat})
		}
		return true

	case "assistant":
		// Cursor emits partial deltas WITH timestamp_ms followed by one final assembled assistant event WITHOUT timestamp_ms.
		var chunk strings.Builder
		if msgObj, ok := obj["message"].(map[string]any); ok {
			if content, ok := msgObj["content"].([]any); ok {
				for _, item := range content {
					if block, ok := item.(map[string]any); ok {
						if t, _ := block["text"].(string); t != "" {
							chunk.WriteString(t)
						}
					}
				}
			} else if t, _ := msgObj["content"].(string); t != "" {
				chunk.WriteString(t)
			}
		}
		txt := chunk.String()
		if txt != "" {
			_, isDelta := obj["timestamp_ms"]
			if isDelta {
				s.mu.Lock()
				if s.summary.Len() < 64*1024 {
					s.summary.WriteString(txt)
				}
				s.mu.Unlock()
				s.emit(AgentEvent{Kind: EventHeartbeat})
			} else {
				s.mu.Lock()
				s.summary.Reset()
				s.summary.WriteString(txt)
				s.mu.Unlock()
				s.emitStep("OUT", truncateMarkdown(txt, 16000), "", line)
			}
		}
		return true

	case "result":
		isErr, _ := obj["is_error"].(bool)
		resTxt, _ := obj["result"].(string)
		if strings.TrimSpace(resTxt) != "" {
			s.mu.Lock()
			prevSum := strings.TrimSpace(s.summary.String())
			s.summary.Reset()
			s.summary.WriteString(resTxt)
			s.mu.Unlock()
			if strings.TrimSpace(resTxt) != prevSum {
				s.emitStep("OUT", truncateMarkdown(resTxt, 16000), "", line)
			}
		}
		if isErr {
			if resTxt == "" {
				resTxt = "Cursor CLI 返回执行错误"
			}
			s.mu.Lock()
			s.resultErr = resTxt
			s.mu.Unlock()
			s.emitStep("SYSTEM", "错误："+resTxt, "", line)
		}
		return true
	}
	return false
}

func describeCursorToolCall(tc map[string]any) (string, string) {
	if len(tc) == 0 {
		return "", ""
	}
	keys := make([]string, 0, len(tc))
	for k := range tc {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := tc[k]
		m, _ := v.(map[string]any)
		args, _ := m["args"].(map[string]any)
		switch {
		case strings.Contains(strings.ToLower(k), "shell") || strings.Contains(strings.ToLower(k), "command"):
			if cmdStr, _ := args["command"].(string); cmdStr != "" {
				return k, "CMD " + cmdStr
			}
		case strings.Contains(strings.ToLower(k), "read"):
			if p, _ := args["path"].(string); p != "" {
				return k, "读取文件 " + p
			}
		case strings.Contains(strings.ToLower(k), "edit") || strings.Contains(strings.ToLower(k), "write"):
			if p, _ := args["path"].(string); p != "" {
				return k, "修改文件 " + p
			}
		}
		if len(args) > 0 {
			b, _ := json.Marshal(args)
			return k, fmt.Sprintf("%s %s", k, truncateLine(string(b), 160))
		}
		return k, k
	}
	return "", ""
}

// OpenCursorDesktop opens the task's project directory inside Cursor Desktop IDE.
// Fire-and-forget launch: never cancels/kills the GUI IDE process tree when the RPC returns.
func OpenCursorDesktop(_ context.Context, desktopPath, repoPath, workDir string) error {
	targetDir := strings.TrimSpace(repoPath)
	if targetDir == "" {
		targetDir = strings.TrimSpace(workDir)
	}
	exe := strings.TrimSpace(desktopPath)
	if strings.HasSuffix(strings.ToLower(exe), ".js") {
		exe = ""
	}
	if exe == "" {
		if runtime.GOOS == "windows" {
			if p, err := exec.LookPath("cursor.exe"); err == nil {
				exe = p
			} else if p, err := exec.LookPath("cursor.cmd"); err == nil {
				exe = p
			} else if p, err := exec.LookPath("cursor"); err == nil {
				exe = p
			}
		} else if p, err := exec.LookPath("cursor"); err == nil {
			exe = p
		}
	}
	if runtime.GOOS == "darwin" {
		if exe != "" && strings.HasSuffix(strings.ToLower(exe), ".app") {
			openArgs := []string{"-a", exe}
			if targetDir != "" {
				openArgs = append(openArgs, targetDir)
			}
			cmd := exec.Command("open", openArgs...)
			if err := cmd.Start(); err != nil {
				return err
			}
			go func() { _ = cmd.Wait() }()
			return nil
		}
		if exe == "" {
			openArgs := []string{"-a", "Cursor"}
			if targetDir != "" {
				openArgs = append(openArgs, targetDir)
			}
			cmd := exec.Command("open", openArgs...)
			if err := cmd.Start(); err != nil {
				return errors.New("未检测到本机 Cursor 桌面端（Cursor.app / cursor）")
			}
			go func() { _ = cmd.Wait() }()
			return nil
		}
	}
	if exe == "" {
		return errors.New("未检测到本机 Cursor 桌面端（cursor）")
	}
	var args []string
	if targetDir != "" {
		args = append(args, targetDir)
	}
	cmd := exec.Command(exe, args...)
	// Only hide console window for .cmd/.bat shims, never hide the native Cursor.exe GUI window!
	if strings.HasSuffix(strings.ToLower(exe), ".cmd") || strings.HasSuffix(strings.ToLower(exe), ".bat") {
		configureCmdWindow(cmd)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
