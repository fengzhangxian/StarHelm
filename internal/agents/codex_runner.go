package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os/exec"
	"runtime"
	"strings"

	"starhelm/internal/domain"
)

// CodexRunner runs OpenAI Codex strictly via the official `codex exec --json` / `codex exec resume --json`
// interface (supporting both standalone Codex CLI and the official Codex CLI bundled inside Codex Desktop).
// StarHelm NEVER reads, copies, or spoofs auth.json credentials or private internal APIs.
type CodexRunner struct{}

func (c *CodexRunner) StationID() domain.StationID { return domain.StationCodex }

func (c *CodexRunner) Start(ctx context.Context, spec RunSpec, emit func(AgentEvent)) (SessionHandle, error) {
	if strings.TrimSpace(spec.ExecutablePath) == "" {
		return nil, errors.New("Codex 未就绪，请安装官方 Codex CLI 或 Codex 桌面端")
	}
	if ShouldUseNativePTY(domain.StationCodex, spec.StationOverride.LaunchMode) {
		return startPTYSession(spec, emit)
	}
	sess := &streamSession{
		spec:             spec,
		emit:             emit,
		detachable:       true,
		running:          true,
		sessionID:        spec.ResumeSessionID,
		buildArgs:        buildCodexArgs,
		customLineParser: parseCodexStreamLine,
	}
	prompt := spec.Prompt
	if spec.ResumeSessionID != "" && strings.TrimSpace(spec.ResumePrompt) != "" {
		prompt = spec.ResumePrompt
	}
	go sess.runTurn(context.Background(), prompt, spec.ResumeSessionID)
	return sess, nil
}

// BuildCodexArgs builds the official non-interactive `codex exec` or `codex exec resume` argument list.
// Prompt is always delivered via stdin (`-`) so multi-line UTF-8 / Chinese prompts are never mangled.
func buildCodexArgs(spec RunSpec, resumeID string) []string {
	mode := spec.PermissionMode
	if mode == "" {
		mode = domain.PermAutonomousLocal
	}

	var args []string
	if strings.TrimSpace(resumeID) != "" {
		args = []string{"exec", "resume", "--json", "--skip-git-repo-check"}
		if m := strings.TrimSpace(spec.Model); m != "" {
			args = append(args, "-m", m)
		}
		if ef := strings.TrimSpace(spec.Effort); ef != "" {
			args = append(args, "-c", fmt.Sprintf(`model_reasoning_effort=%q`, ef))
		}
		sb := strings.ToLower(strings.TrimSpace(spec.Sandbox))
		switch mode {
		case domain.PermReadOnly:
			args = append(args, "-c", `sandbox_mode="read-only"`, "-c", `approval_policy="never"`)
		case domain.PermEditable:
			args = append(args, "-c", `sandbox_mode="workspace-write"`, "-c", `approval_policy="never"`)
		default:
			if sb == "off" {
				args = append(args, "-c", `sandbox_mode="danger-full-access"`, "-c", `approval_policy="never"`, "--trust")
			} else {
				args = append(args, "-c", `sandbox_mode="workspace-write"`, "-c", `approval_policy="never"`, "--trust")
			}
		}
		if strings.TrimSpace(spec.CustomArgs) != "" {
			args = append(args, splitCustomArgs(spec.CustomArgs)...)
		}
		args = append(args, strings.TrimSpace(resumeID), "-")
		return args
	}

	args = []string{"exec", "--json", "--skip-git-repo-check"}
	if wd := strings.TrimSpace(spec.WorkDir); wd != "" {
		args = append(args, "-C", wd)
	}
	if m := strings.TrimSpace(spec.Model); m != "" {
		args = append(args, "-m", m)
	}
	if ef := strings.TrimSpace(spec.Effort); ef != "" {
		args = append(args, "-c", fmt.Sprintf(`model_reasoning_effort=%q`, ef))
	}
	if dirHasFiles(spec.AttachDir) {
		args = append(args, "--add-dir", spec.AttachDir)
	}
	sb := strings.ToLower(strings.TrimSpace(spec.Sandbox))
	switch mode {
	case domain.PermReadOnly:
		args = append(args, "-s", "read-only", "-c", `approval_policy="never"`)
	case domain.PermEditable:
		args = append(args, "-s", "workspace-write", "-c", `approval_policy="never"`)
	default: // PermAutonomousLocal
		if sb == "off" {
			args = append(args, "-s", "danger-full-access", "-c", `approval_policy="never"`, "--trust")
		} else {
			args = append(args, "-s", "workspace-write", "-c", `approval_policy="never"`, "--trust")
		}
	}
	if strings.TrimSpace(spec.CustomArgs) != "" {
		args = append(args, splitCustomArgs(spec.CustomArgs)...)
	}
	args = append(args, "-")
	return args
}

// parseCodexStreamLine parses official `codex exec --json` JSONL events.
func parseCodexStreamLine(s *streamSession, line string) bool {
	var obj map[string]any
	if err := json.Unmarshal([]byte(line), &obj); err != nil {
		return false
	}
	typ, _ := obj["type"].(string)
	if typ == "" {
		return false
	}
	// Capture thread_id / session_id
	for _, k := range []string{"thread_id", "threadId", "session_id", "sessionId"} {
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
	case "thread.started":
		tid, _ := obj["thread_id"].(string)
		s.emitStep("TOOL", fmt.Sprintf("Codex 会话已启动 (%s)", truncateLine(tid, 36)), "", line)
		return true

	case "turn.started":
		s.emit(AgentEvent{Kind: EventHeartbeat})
		return true

	case "item.started":
		item, _ := obj["item"].(map[string]any)
		if item == nil {
			return true
		}
		itemType, _ := item["type"].(string)
		if itemType == "command_execution" {
			cmdStr, _ := item["command"].(string)
			if cmdStr != "" {
				if hit, matched := DetectHighRiskAction(cmdStr); hit {
					s.interceptHighRisk(matched, "CMD "+truncateLine(cmdStr, 160))
				}
				s.emitStep("CMD", truncateLine(cmdStr, 220), "", line)
			}
		} else if itemType == "mcp_tool_call" {
			srv, _ := item["server"].(string)
			tool, _ := item["tool"].(string)
			label := fmt.Sprintf("MCP %s.%s", srv, tool)
			checkText := srv + " " + tool
			if rawArgs, ok := item["arguments"]; ok && rawArgs != nil {
				if b, mErr := json.Marshal(rawArgs); mErr == nil {
					checkText += " " + string(b)
				}
			}
			if hit, matched := DetectHighRiskAction(checkText); hit {
				s.interceptHighRisk(matched, truncateLine(label, 160))
			}
			s.emitStep("TOOL", label, "", line)
		}
		return true

	case "item.completed":
		item, _ := obj["item"].(map[string]any)
		if item == nil {
			return true
		}
		itemType, _ := item["type"].(string)
		switch itemType {
		case "agent_message":
			txt, _ := item["text"].(string)
			if strings.TrimSpace(txt) != "" {
				s.mu.Lock()
				if s.summary.Len() > 0 {
					s.summary.WriteString("\n\n")
				}
				s.summary.WriteString(txt)
				s.mu.Unlock()
				s.emitStep("OUT", truncateMarkdown(txt, 16000), "", line)
			}
		case "reasoning":
			txt, _ := item["text"].(string)
			if strings.TrimSpace(txt) != "" {
				s.emitStep("THINK", truncateLine(txt, 260), "", line)
			}
		case "command_execution":
			cmdStr, _ := item["command"].(string)
			exitCode, _ := item["exit_code"].(float64)
			status, _ := item["status"].(string)
			detail := fmt.Sprintf("exit=%d (%s)", int(exitCode), status)
			if cmdStr != "" {
				s.emitStep("CMD", truncateLine(cmdStr, 200), detail, line)
			}
		case "file_change":
			changes, _ := item["changes"].([]any)
			var paths []string
			for _, ch := range changes {
				if cm, ok := ch.(map[string]any); ok {
					if p, _ := cm["path"].(string); p != "" {
						k, _ := cm["kind"].(string)
						paths = append(paths, strings.TrimSpace(k+" "+p))
					}
				}
			}
			if len(paths) > 0 {
				s.emitStep("TOOL", "文件改动："+truncateLine(strings.Join(paths, ", "), 220), "", line)
			}
		case "mcp_tool_call":
			srv, _ := item["server"].(string)
			tool, _ := item["tool"].(string)
			st, _ := item["status"].(string)
			s.emitStep("TOOL", fmt.Sprintf("MCP %s.%s (%s)", srv, tool, st), "", line)
		case "error":
			msg, _ := item["message"].(string)
			if msg != "" {
				s.emitStep("SYSTEM", "Codex 错误："+msg, "", line)
			}
		}
		return true

	case "turn.completed":
		s.emit(AgentEvent{Kind: EventHeartbeat})
		return true

	case "turn.failed", "error":
		errMsg, _ := obj["message"].(string)
		if errObj, ok := obj["error"].(map[string]any); ok {
			if m, _ := errObj["message"].(string); m != "" {
				errMsg = m
			}
		}
		if errMsg == "" {
			errMsg = "Codex 执行返回错误"
		}
		s.mu.Lock()
		s.resultErr = errMsg
		s.mu.Unlock()
		s.emitStep("SYSTEM", "错误："+errMsg, "", line)
		return true
	}
	return false
}

// OpenCodexDesktop opens Codex Desktop directly to the specified thread using the official `codex://` protocol.
// Fire-and-forget launch: never attaches a cancellable context or killProcessTree so the launched desktop app stays alive.
func OpenCodexDesktop(_ context.Context, sessionID string) error {
	target := "codex://"
	if sid := strings.TrimSpace(sessionID); sid != "" {
		target = "codex://threads/" + url.PathEscape(sid)
	}
	return openOSURI(target)
}

func openOSURI(uri string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", uri)
		configureCmdWindow(cmd)
	case "darwin":
		cmd = exec.Command("open", uri)
	default:
		cmd = exec.Command("xdg-open", uri)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
