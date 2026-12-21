package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestBuildArgsIsolationAndPermissionModes(t *testing.T) {
	mcpPath, err := EnsureEmptyMCPConfig(t.TempDir())
	if err != nil {
		t.Fatalf("EnsureEmptyMCPConfig: %v", err)
	}
	raw, err := os.ReadFile(mcpPath)
	if err != nil || string(raw) != `{"mcpServers":{}}` {
		t.Fatalf("unexpected empty mcp config: %s (%v)", string(raw), err)
	}

	// 1. Claude hard_deny + readonly + resume + custom args (prompt sent via stdin, NOT argv!)
	args := buildClaudeArgs(RunSpec{
		AttachDir:       `D:\attach`,
		ResumeSessionID: "sess-123",
		PermissionMode:  domain.PermReadOnly,
		IsolationPolicy: domain.IsolationHardDeny,
		CustomArgs:      "--model claude-sonnet",
	}, "sess-123")
	if !slices.Contains(args, "--disallowedTools") || !slices.Contains(args, "mcp__dida365__complete_task") {
		t.Fatalf("expected --disallowedTools with dida write tool, got %v", args)
	}
	if !slices.Contains(args, "--resume") || !slices.Contains(args, "plan") || !slices.Contains(args, "--dangerously-skip-permissions") || !slices.Contains(args, "--model") {
		t.Fatalf("missing expected claude flags: %v", args)
	}

	// 2. Claude full_isolation + autonomous_local uses official --dangerously-skip-permissions + --strict-mcp-config + --model/--effort
	argsFull := buildClaudeArgs(RunSpec{
		PermissionMode:  domain.PermAutonomousLocal,
		Model:           "opus",
		Effort:          "high",
		IsolationPolicy: domain.IsolationFull,
		EmptyMCPConfig:  mcpPath,
	}, "")
	for _, want := range []string{"--strict-mcp-config", mcpPath, "--dangerously-skip-permissions", "--model", "opus", "--effort", "high"} {
		if !slices.Contains(argsFull, want) {
			t.Fatalf("expected %q in claude autonomous_local args, got %v", want, argsFull)
		}
	}
	// Hard-deny applies source writeback blocks EVEN in autonomous_local, while allow_write keeps zero tool bans!
	argsAutoDefault := buildClaudeArgs(RunSpec{
		PermissionMode:  domain.PermAutonomousLocal,
		IsolationPolicy: domain.IsolationHardDeny,
	}, "")
	if !slices.Contains(argsAutoDefault, "--disallowedTools") || !slices.Contains(argsAutoDefault, "mcp__magpie__yunxiao__update_work_item") {
		t.Fatalf("claude autonomous_local hard_deny must block source writeback tools: %v", argsAutoDefault)
	}
	if slices.Contains(argsAutoDefault, "mcp__magpie__yunxiao__create_change_request") {
		t.Fatalf("claude hard_deny must NOT block MR/pipeline dev tools: %v", argsAutoDefault)
	}
	argsAllowWrite := buildClaudeArgs(RunSpec{
		PermissionMode:  domain.PermAutonomousLocal,
		IsolationPolicy: domain.IsolationAllowWrite,
	}, "")
	if slices.Contains(argsAllowWrite, "--disallowedTools") || slices.Contains(argsAllowWrite, "--add-dir") {
		t.Fatalf("claude autonomous_local allow_write must keep minimal args without --disallowedTools/--add-dir: %v", argsAllowWrite)
	}

	// 3. Agy official stream-json headless protocol + source isolation across modes
	agySettingsGuard, err := EnsureAgySettingsConfig(t.TempDir(), domain.IsolationFull, domain.PermEditable)
	if err != nil {
		t.Fatalf("EnsureAgySettingsConfig(editable): %v", err)
	}
	agySettingsRaw, _ := os.ReadFile(agySettingsGuard)
	if !strings.Contains(string(agySettingsRaw), `"mcp(*)"`) || !strings.Contains(string(agySettingsRaw), `"command(git push)"`) {
		t.Fatalf("unexpected agy guarded settings content: %s", string(agySettingsRaw))
	}
	agySettingsAutoDeny, err := EnsureAgySettingsConfig(t.TempDir(), domain.IsolationHardDeny, domain.PermAutonomousLocal)
	if err != nil {
		t.Fatalf("EnsureAgySettingsConfig(auto hard_deny): %v", err)
	}
	agyDenyRaw, _ := os.ReadFile(agySettingsAutoDeny)
	if !strings.Contains(string(agyDenyRaw), `"mcp(magpie/yunxiao__update_work_item)"`) || strings.Contains(string(agyDenyRaw), `"command(git push)"`) {
		t.Fatalf("expected agy autonomous_local hard_deny to block source writeback only, got: %s", string(agyDenyRaw))
	}
	agySettingsAllowWrite, err := EnsureAgySettingsConfig(t.TempDir(), domain.IsolationAllowWrite, domain.PermAutonomousLocal)
	if err != nil {
		t.Fatalf("EnsureAgySettingsConfig(auto allow_write): %v", err)
	}
	if agySettingsAllowWrite != "" {
		t.Fatalf("expected empty agy settings path for autonomous_local allow_write, got %q", agySettingsAllowWrite)
	}
	agyArgs := buildAgyArgs(RunSpec{
		AttachDir:         `D:\attach`,
		PermissionMode:    domain.PermReadOnly,
		Model:             "gemini-4-neon-high",
		Effort:            "xhigh",
		AgySettingsConfig: agySettingsGuard,
	}, "conv-9")
	for _, want := range []string{"--input-format", "stream-json", "--output-format", "--conversation", "conv-9", "--model", "gemini-4-neon-high", "--effort", "xhigh", "--sandbox", "plan", "--dangerously-skip-permissions", "--settings", agySettingsGuard} {
		if !slices.Contains(agyArgs, want) {
			t.Fatalf("missing official agy flag %q in %v", want, agyArgs)
		}
	}
	if slices.Contains(agyArgs, "--disable-slash-commands") || slices.Contains(agyArgs, "--print") {
		t.Fatalf("agy readonly args must NOT pass --disable-slash-commands or bare --print: %v", agyArgs)
	}
	// Agy autonomous_local keeps minimal flags: --input-format stream-json --output-format stream-json --dangerously-skip-permissions (no --mode, no --disable-slash-commands, no --sandbox)
	agyAutoArgs := buildAgyArgs(RunSpec{
		PermissionMode: domain.PermAutonomousLocal,
		Model:          "claude-opus-5-5-high",
		Effort:         "max",
	}, "")
	for _, want := range []string{"--input-format", "stream-json", "--output-format", "--dangerously-skip-permissions", "--model", "claude-opus-5-5-high", "--effort", "max"} {
		if !slices.Contains(agyAutoArgs, want) {
			t.Fatalf("expected %q in agy autonomous_local, got %v", want, agyAutoArgs)
		}
	}
	if slices.Contains(agyAutoArgs, "--sandbox") || slices.Contains(agyAutoArgs, "--disable-slash-commands") || slices.Contains(agyAutoArgs, "--mode") {
		t.Fatalf("agy autonomous_local must stay minimal without --sandbox/--disable-slash-commands/--mode: %v", agyAutoArgs)
	}
	// 4. Claude PermEditable passes --dangerously-skip-permissions (never interactive prompts) while keeping --disallowedTools
	claudeEditArgs := buildClaudeArgs(RunSpec{PermissionMode: domain.PermEditable, IsolationPolicy: domain.IsolationHardDeny}, "")
	if slices.Contains(claudeEditArgs, "default") || slices.Contains(claudeEditArgs, "bypassPermissions") || !slices.Contains(claudeEditArgs, "--dangerously-skip-permissions") {
		t.Fatalf("claude editable args must pass --dangerously-skip-permissions without invalid permission modes: %v", claudeEditArgs)
	}
	// 5. Orca launch args target Orca Desktop workspace, honor detected default agent, and include --model/--effort when provided
	orcaArgs := buildOrcaLaunchArgs(RunSpec{
		TaskID: "t99",
		Model:  "opus",
		Effort: "high",
	}, "do work", orcaLaunchTarget{WorktreeSelector: "id:wt-123", DisplayWorkspace: "mywork"}, "antigravity")
	for _, want := range []string{"agent", "launch", "--worktree", "id:wt-123", "--agent", "antigravity", "--surface", "terminal", "--model", "opus", "--effort", "high"} {
		if !slices.Contains(orcaArgs, want) {
			t.Fatalf("missing expected orca flag %q in %v", want, orcaArgs)
		}
	}
	// Explicit spec.SubAgent MUST override dynamic defaultAgent so dispatch never drifts between claude and antigravity
	explicitOrcaArgs := buildOrcaLaunchArgs(RunSpec{
		TaskID:   "t100",
		SubAgent: "antigravity",
		Model:    "gemini-4-neon-high",
		Effort:   "high",
	}, "", orcaLaunchTarget{WorktreeSelector: "id:wt-123"}, "claude")
	idxAgent := slices.Index(explicitOrcaArgs, "--agent")
	if idxAgent < 0 || idxAgent+1 >= len(explicitOrcaArgs) || explicitOrcaArgs[idxAgent+1] != "antigravity" {
		t.Fatalf("expected explicit spec.SubAgent=antigravity to override defaultAgent=claude, got %v", explicitOrcaArgs)
	}
	if slices.Contains(explicitOrcaArgs, "claude") {
		t.Fatalf("unexpected fallback agent claude in %v", explicitOrcaArgs)
	}
	info := extractOrcaLaunchInfo([]byte(`{"result":{"worktreeId":"wt-1","launch":{"orcaSessionId":"os-9","outcome":{"handle":"term_7","paneKey":"pk-2"}}}}`))
	if info.TerminalHandle != "term_7" || info.OrcaSessionID != "os-9" || info.WorktreeID != "wt-1" || info.PaneKey != "pk-2" {
		t.Fatalf("extractOrcaLaunchInfo unexpected: %+v", info)
	}
	// 6. Live UpdateRunConfig updates spec safely
	sess := &streamSession{spec: RunSpec{PermissionMode: domain.PermEditable}}
	sess.UpdateRunConfig("opus", "max", domain.PermAutonomousLocal, "off", "")
	if sess.spec.Model != "opus" || sess.spec.Effort != "max" || sess.spec.PermissionMode != domain.PermAutonomousLocal || sess.spec.Sandbox != "off" {
		t.Fatalf("UpdateRunConfig did not apply: %+v", sess.spec)
	}
	// 7. T3 Code official `t3 thread start` args & threadId extraction
	t3Args := buildT3ThreadStartArgs(RunSpec{
		TaskTitle:  "排查推送延迟",
		Model:      "opus",
		Effort:     "high",
		CustomArgs: "--provider claudeAgent",
	}, `/workspace/demo-repo`)
	for _, want := range []string{"thread", "start", "--json", "--title", "排查推送延迟", "--model", "opus", "--option", "effort=high", "--provider", "claudeAgent", `/workspace/demo-repo`, "-"} {
		if !slices.Contains(t3Args, want) {
			t.Fatalf("missing expected t3 flag %q in %v", want, t3Args)
		}
	}
	// T3 Code explicit SubAgent + default fallback model + codex reasoningEffort option
	t3AgyArgs := buildT3ThreadStartArgs(RunSpec{
		TaskTitle:            "排查推送延迟",
		SubAgent:             "antigravity",
		SubAgentDefaultModel: "gemini-4-neon",
		Effort:               "high",
	}, `/workspace/demo-repo`)
	for _, want := range []string{"--provider", "antigravity", "--model", "gemini-4-neon", "--option", "effort=high"} {
		if !slices.Contains(t3AgyArgs, want) {
			t.Fatalf("missing expected t3 sub-agent flag %q in %v", want, t3AgyArgs)
		}
	}
	t3CodexArgs := buildT3ThreadStartArgs(RunSpec{
		SubAgent: "codex",
		Model:    "gpt-6-astra",
		Effort:   "xhigh",
	}, `/workspace/demo-repo`)
	for _, want := range []string{"--provider", "codex", "--model", "gpt-6-astra", "--option", "reasoningEffort=xhigh"} {
		if !slices.Contains(t3CodexArgs, want) {
			t.Fatalf("missing expected t3 codex flag %q in %v", want, t3CodexArgs)
		}
	}
	if got := extractT3ThreadID([]byte(`{"threadId":"thread:project:abc:123"}`)); got != "thread:project:abc:123" {
		t.Fatalf("extractT3ThreadID failed: got %q", got)
	}
	// Reject bogus single-brace/stderr lines while still recovering JSON after warning prefix
	if got := extractT3ThreadID([]byte("{\n  \"error\": \"bad\"\n}")); got != "" {
		t.Fatalf("extractT3ThreadID must reject bogus brace/error JSON, got %q", got)
	}
	if got := extractT3ThreadID([]byte("(node:123) Warning: experimental\n{\"threadId\":\"thread:project:xyz:999\"}")); got != "thread:project:xyz:999" {
		t.Fatalf("extractT3ThreadID must strip leading warning before JSON, got %q", got)
	}
	// Orca worktree create slug must include RunID suffix so retries never collide on worktree name
	wtArgs := buildOrcaLaunchArgs(RunSpec{TaskID: "task_1234", RunID: "run_abcd"}, "go", orcaLaunchTarget{GitRepoID: "repo-1"}, "antigravity")
	if !slices.Contains(wtArgs, "starhelm-task_1234-run_abcd") {
		t.Fatalf("expected run-scoped orca worktree slug, got %v", wtArgs)
	}
	// Orca chat session SendInput must refuse cleanly instead of calling terminal send on orca_session_id:
	chatOrca := &orcaSession{sessionID: "orca_session_id:abc-123"}
	if err := chatOrca.SendInput(t.Context(), "hi"); err == nil || !strings.Contains(err.Error(), "Chat") {
		t.Fatalf("expected explicit Chat-tab error on SendInput, got %v", err)
	}
	// Stopped sessions must reject SendInput immediately
	stoppedT3 := &t3Session{sessionID: "tid-1", detached: true}
	if err := stoppedT3.SendInput(t.Context(), "hi"); err == nil {
		t.Fatalf("expected error sending input to detached t3Session")
	}
}

func TestHighRiskDetectorAndUnifiedPrompt(t *testing.T) {
	cases := []struct {
		text string
		want bool
	}{
		{"git push origin main", true},
		{"kubectl delete pod api-1", true},
		{"rm -rf /tmp/prod", true},
		{"mcp__dida365__complete_task {}", true},
		{"git status && go test ./...", false},
	}
	for _, tc := range cases {
		got, _ := DetectHighRiskAction(tc.text)
		if got != tc.want {
			t.Fatalf("DetectHighRiskAction(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}

	prompt := BuildUnifiedPrompt(domain.Task{
		Title:          "修复导出超时",
		Description:    "查询超过 30 秒超时",
		SourceLabel:    "云效工作项",
		PermissionMode: domain.PermAutonomousLocal,
		ExtraNotes:     "先分析再改码",
		Attachments:    []domain.Attachment{{Name: "err.log", StoredPath: `D:\att\err.log`}},
	}, []domain.BatchSubtask{{Title: "子任务A", SourceLbl: "滴答清单"}}, `D:\att`, domain.IsolationHardDeny)
	for _, needle := range []string{"修复导出超时", "查询超过 30 秒超时", "先分析再改码", "子任务A", `D:\att\err.log`} {
		if !strings.Contains(prompt, needle) {
			t.Fatalf("expected prompt to contain %q, got:\n%s", needle, prompt)
		}
	}
	// Verify all 4 isolation policies inject the exact right prompt boundary (or none for allow_write).
	if !strings.Contains(prompt, "【任务回写约束：硬禁写入】") {
		t.Fatalf("expected hard_deny prompt directive, got:\n%s", prompt)
	}
	promptGate := BuildUnifiedPrompt(domain.Task{Title: "T"}, nil, "", domain.IsolationPromptGate)
	if !strings.Contains(promptGate, "【任务回写约束：卡点拦截】") {
		t.Fatalf("expected prompt_gate directive, got:\n%s", promptGate)
	}
	promptFull := BuildUnifiedPrompt(domain.Task{Title: "T"}, nil, "", domain.IsolationFull)
	if !strings.Contains(promptFull, "【任务回写约束：完全隔离】") {
		t.Fatalf("expected full_isolation directive, got:\n%s", promptFull)
	}
	promptAllow := BuildUnifiedPrompt(domain.Task{Title: "T"}, nil, "", domain.IsolationAllowWrite)
	if strings.Contains(promptAllow, "【任务回写约束") {
		t.Fatalf("expected allow_write prompt NOT to inject isolation directive, got:\n%s", promptAllow)
	}
	for _, forbidden := range []string{"执行权限与安全边界", "禁止把附件复制到代码仓库", "external_task_data"} {
		if strings.Contains(prompt, forbidden) {
			t.Fatalf("expected clean prompt NOT to contain %q, got:\n%s", forbidden, prompt)
		}
	}
}

func TestStreamSessionParseStreamLine(t *testing.T) {
	var events []AgentEvent
	sess := &streamSession{
		spec: RunSpec{TaskID: "t1", RunID: "r1"},
		emit: func(ev AgentEvent) { events = append(events, ev) },
	}

	// 1. Assistant thinking + high-risk tool_use + text + session_id
	msg := map[string]any{
		"type":       "assistant",
		"session_id": "sid-abc",
		"message": map[string]any{
			"content": []any{
				map[string]any{"type": "thinking", "thinking": "先定位缓存失效点"},
				map[string]any{"type": "tool_use", "name": "Bash", "input": map[string]any{"command": "git push origin main"}},
				map[string]any{"type": "text", "text": "已完成根因定位"},
			},
		},
	}
	b, _ := json.Marshal(msg)
	sess.parseStreamLine(string(b))
	sess.parseStreamLine("plain fallback log line")

	if sess.SessionID() != "sid-abc" {
		t.Fatalf("expected sessionID sid-abc, got %s", sess.SessionID())
	}
	var gotSession, gotCP, gotPlain bool
	for _, ev := range events {
		if ev.Kind == EventSessionID && ev.SessionID == "sid-abc" {
			gotSession = true
		}
		if ev.Kind == EventCheckpoint && ev.Checkpoint != nil && ev.Checkpoint.HighRisk {
			gotCP = true
		}
		if ev.Kind == EventStep && ev.Step != nil && ev.Step.Title == "plain fallback log line" {
			gotPlain = true
		}
	}
	if !gotSession || !gotCP || !gotPlain {
		t.Fatalf("expected session=%v cp=%v plain=%v", gotSession, gotCP, gotPlain)
	}
}

func TestReadLinesBoundedAndLongHighRiskCommand(t *testing.T) {
	// 1. Line exceeding maxBytes must be truncated and drained cleanly so subsequent lines are still read.
	hugeLine := strings.Repeat("A", 128*1024)
	input := "line-1\n" + hugeLine + "\nline-3\n"
	var got []string
	readLinesBounded(strings.NewReader(input), 1024, func(line string) {
		got = append(got, line)
	})
	if len(got) != 3 {
		t.Fatalf("expected 3 lines, got %d", len(got))
	}
	if got[0] != "line-1" || got[2] != "line-3" {
		t.Fatalf("unexpected boundary lines: %q .. %q", got[0], got[2])
	}
	if len(got[1]) > 1024 {
		t.Fatalf("expected truncated oversized line <= 1024 bytes, got %d", len(got[1]))
	}

	// 2. High-risk command hidden past 2000 chars must still trigger EventCheckpoint.
	var events []AgentEvent
	sess := &streamSession{
		spec: RunSpec{TaskID: "t2", RunID: "r2"},
		emit: func(ev AgentEvent) { events = append(events, ev) },
	}
	longCmd := fmt.Sprintf("echo %s && git push --force origin main", strings.Repeat("x", 2400))
	msg := map[string]any{
		"type": "assistant",
		"message": map[string]any{
			"content": []any{
				map[string]any{"type": "tool_use", "name": "Bash", "input": map[string]any{"command": longCmd}},
			},
		},
	}
	b, _ := json.Marshal(msg)
	sess.parseStreamLine(string(b))
	var gotCP bool
	for _, ev := range events {
		if ev.Kind == EventCheckpoint && ev.Checkpoint != nil && ev.Checkpoint.HighRisk {
			gotCP = true
		}
	}
	if !gotCP {
		t.Fatalf("expected high-risk checkpoint even when dangerous command is past 2000 chars")
	}
}

func TestDestructiveStreamSessionSteerQueueHighRiskBypassAndArgs(t *testing.T) {
	// 1. splitCustomArgs preserves quoted flags
	gotArgs := splitCustomArgs(`--model "claude sonnet" --tag 'my val' --fast`)
	wantArgs := []string{"--model", "claude sonnet", "--tag", "my val", "--fast"}
	if !slices.Equal(gotArgs, wantArgs) {
		t.Fatalf("splitCustomArgs = %#v, want %#v", gotArgs, wantArgs)
	}

	// 2. SendInput queues when turn is running, rejects after Abort/Detach/Completed
	sess := &streamSession{
		spec:      RunSpec{TaskID: "t3", RunID: "r3"},
		sessionID: "sid-live",
		running:   true,
	}
	if err := sess.SendInput(t.Context(), "补充指令1"); err != nil {
		t.Fatalf("SendInput while running: %v", err)
	}
	if len(sess.pendingPrompts) != 1 || sess.pendingPrompts[0] != "补充指令1" {
		t.Fatalf("expected prompt queued in pendingPrompts, got %#v", sess.pendingPrompts)
	}
	_ = sess.Abort()
	if len(sess.pendingPrompts) != 0 {
		t.Fatalf("Abort must clear pendingPrompts")
	}
	if err := sess.SendInput(t.Context(), "中止后指令"); err == nil {
		t.Fatalf("SendInput after Abort must fail")
	}

	// 3. Approving high-risk action grants ONE-TIME bypass (no infinite loop), while other high-risk action still blocks
	var cpCount int
	sess2 := &streamSession{
		spec:      RunSpec{TaskID: "t4", RunID: "r4"},
		sessionID: "sid-hr",
		running:   true,
		emit: func(ev AgentEvent) {
			if ev.Kind == EventCheckpoint {
				cpCount++
			}
		},
	}
	mkTool := func(cmd string) string {
		b, _ := json.Marshal(map[string]any{
			"type": "assistant",
			"message": map[string]any{
				"content": []any{map[string]any{"type": "tool_use", "name": "Bash", "input": map[string]any{"command": cmd}}},
			},
		})
		return string(b)
	}
	sess2.parseStreamLine(mkTool("git push origin feat"))
	if cpCount != 1 {
		t.Fatalf("expected 1st high-risk command to trigger checkpoint, got %d", cpCount)
	}
	// User approves ("放行该动作")
	if err := sess2.SendInput(t.Context(), "已选决定：放行该动作"); err != nil {
		t.Fatalf("SendInput approve: %v", err)
	}
	// Retry same action -> bypassed ONCE!
	sess2.parseStreamLine(mkTool("git push origin feat"))
	if cpCount != 1 {
		t.Fatalf("expected approved high-risk command to bypass once (no infinite loop), got cpCount=%d", cpCount)
	}
	// Subsequent high-risk command -> MUST trigger checkpoint again!
	sess2.parseStreamLine(mkTool("git push origin feat"))
	if cpCount != 2 {
		t.Fatalf("expected bypass to be strictly one-time, got cpCount=%d", cpCount)
	}

	// 4. Detached session must ignore further stream lines
	_ = sess2.Detach()
	sess2.parseStreamLine(mkTool("rm -rf /prod"))
	if cpCount != 2 {
		t.Fatalf("expected detached session to stop emitting checkpoints, got cpCount=%d", cpCount)
	}
}

func TestOfficialAgyStreamJSONAndOrcaReceiptParsing(t *testing.T) {
	// 1. FormatAgyStreamInput produces valid official NDJSON user event
	stdinLine := FormatAgyStreamInput("测试多行\n提示词 & | %")
	var uMsg map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdinLine)), &uMsg); err != nil {
		t.Fatalf("FormatAgyStreamInput invalid JSON: %v", err)
	}
	if uMsg["event"] != "user" {
		t.Fatalf("expected event=user, got %v", uMsg["event"])
	}

	// 2. Parse official Antigravity NDJSON stream events (init, step_update tool + high-risk, agent_response, result)
	var events []AgentEvent
	sess := &streamSession{
		spec: RunSpec{TaskID: "agy-t1", RunID: "agy-r1"},
		emit: func(ev AgentEvent) { events = append(events, ev) },
	}
	sess.parseStreamLine(`{"event":"init","conversation_id":"conv-agy-777","init":{"cwd":"/repo","permission_mode":"request-review"}}`)
	sess.parseStreamLine(`{"event":"step_update","step_update":{"conversation_id":"conv-agy-777","step_index":1,"state":"ACTIVE","step_type":"agent_response","text_delta":"正在排查"}}`)
	sess.parseStreamLine(`{"event":"step_update","step_update":{"conversation_id":"conv-agy-777","step_index":2,"state":"DONE","step_type":"tool","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"git push --force origin main"}}}}`)
	sess.parseStreamLine(`{"event":"result","result":{"conversation_id":"conv-agy-777","status":"SUCCESS","response":"最终修复结论"}}`)

	if sess.SessionID() != "conv-agy-777" {
		t.Fatalf("expected conversation_id conv-agy-777, got %s", sess.SessionID())
	}
	var gotCP, gotOut bool
	for _, ev := range events {
		if ev.Kind == EventCheckpoint && ev.Checkpoint != nil && ev.Checkpoint.HighRisk {
			gotCP = true
		}
		if ev.Kind == EventStep && ev.Step != nil && strings.Contains(ev.Step.Title, "最终修复结论") {
			gotOut = true
		}
	}
	if !gotCP || !gotOut {
		t.Fatalf("expected agy high-risk checkpoint=%v and final result out=%v", gotCP, gotOut)
	}

	// 3. Antigravity ERROR result status populates resultErr
	sessErr := &streamSession{spec: RunSpec{TaskID: "agy-e", RunID: "agy-re"}, emit: func(AgentEvent) {}}
	sessErr.parseStreamLine(`{"event":"result","result":{"status":"ERROR","error":"authentication required"}}`)
	if !strings.Contains(sessErr.resultErr, "authentication required") {
		t.Fatalf("expected resultErr captured from agy ERROR envelope, got %q", sessErr.resultErr)
	}

	// 4. Orca modern (worktree create + agent launch) & legacy terminal handle extraction
	modern := []byte(`{"id":"rpc-req-uuid-1","ok":true,"result":{"launch":{"outcome":{"kind":"terminal","handle":"term_modern_99","paneKey":"tab1:leaf1"}}}}`)
	if info := extractOrcaLaunchInfo(modern); info.TerminalHandle != "term_modern_99" || info.PaneKey != "tab1:leaf1" {
		t.Fatalf("expected term_modern_99/tab1:leaf1, got %+v", info)
	}
	agentLaunch := []byte(`{"id":"rpc-req-uuid-2","ok":true,"result":{"worktreeId":"wt1","outcome":{"kind":"terminal","handle":"term_launch_77","orcaSessionId":"os-77","paneKey":"tab2:leaf2"}}}`)
	if info := extractOrcaLaunchInfo(agentLaunch); info.TerminalHandle != "term_launch_77" || info.OrcaSessionID != "os-77" || info.PaneKey != "tab2:leaf2" {
		t.Fatalf("expected term_launch_77/os-77/tab2:leaf2, got %+v", info)
	}
	// JSON-RPC envelope "id" MUST NEVER be mistaken for a terminal handle!
	noHandle := []byte(`{"id":"rpc-req-uuid-3","ok":true,"result":{"outcome":{"kind":"chat","orcaSessionId":"chat-33"}}}`)
	if info := extractOrcaLaunchInfo(noHandle); info.TerminalHandle != "" || info.OrcaSessionID != "chat-33" {
		t.Fatalf("expected empty TerminalHandle + chat-33 (never JSON-RPC id), got %+v", info)
	}
	legacy := []byte(`{"result":{"agentTerminalHandle":"term_legacy_88"}}`)
	if h := extractOrcaTerminalHandle(legacy); h != "term_legacy_88" {
		t.Fatalf("expected term_legacy_88, got %q", h)
	}
}

func TestOrcaPaneAlreadyLiveFallback(t *testing.T) {
	if !isOrcaPaneAlreadyLiveErr(`{"ok":false,"error":{"code":"agent_launch_pane_already_live","message":"agent_launch_pane_already_live"}}`) {
		t.Fatalf("expected isOrcaPaneAlreadyLiveErr to detect agent_launch_pane_already_live")
	}
	if isOrcaPaneAlreadyLiveErr(`{"ok":false,"error":{"code":"worktree_not_found"}}`) {
		t.Fatalf("expected unrelated Orca error not to match isOrcaPaneAlreadyLiveErr")
	}

	agyCmd := buildOrcaTerminalFallbackCommand("antigravity", RunSpec{
		Model:          "gemini-4-neon-high",
		Effort:         "high",
		PermissionMode: domain.PermAutonomousLocal,
	})
	for _, want := range []string{"agy", "--model gemini-4-neon-high", "--effort high", "--dangerously-skip-permissions"} {
		if !strings.Contains(agyCmd, want) {
			t.Fatalf("expected agy fallback command to contain %q, got %q", want, agyCmd)
		}
	}

	codexCmd := buildOrcaTerminalFallbackCommand("codex", RunSpec{
		Model:          "gpt-5.4",
		Effort:         "high",
		PermissionMode: domain.PermReadOnly,
	})
	for _, want := range []string{"codex", "-m gpt-5.4", quoteOrcaShellArg(`model_reasoning_effort="high"`), "-s read-only"} {
		if !strings.Contains(codexCmd, want) {
			t.Fatalf("expected codex fallback command to contain %q, got %q", want, codexCmd)
		}
	}

	fbArgs := buildOrcaTerminalFallbackArgs(
		orcaLaunchTarget{WorktreeSelector: "id:repo1::D:\\cc-default", DisplayWorkspace: "cc-default"},
		"antigravity",
		RunSpec{TaskTitle: "排查并修复中豪建设网站安全漏洞", Model: "gemini-4-neon-high", Effort: "high"},
	)
	joined := strings.Join(fbArgs, " ")
	for _, want := range []string{"terminal create", "--worktree id:repo1::D:\\cc-default", "--command", "--focus", "--keep-open", "--json"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected fallback args to contain %q, got %v", want, fbArgs)
		}
	}

	termCreateJSON := []byte(`{"id":"req-1","ok":true,"result":{"terminal":{"handle":"term_new_1","worktreeId":"repo1::D:\\cc-default","worktreePath":"D:\\cc-default","tabId":"tab9","leafId":"leaf9"}}}`)
	info := extractOrcaLaunchInfo(termCreateJSON)
	if info.TerminalHandle != "term_new_1" || info.WorktreeID != "repo1::D:\\cc-default" || info.PaneKey != "tab9:leaf9" {
		t.Fatalf("expected terminal create metadata extracted, got %+v", info)
	}
	if screenLooksLikeAgentTUIReady([]string{"Microsoft Windows [Version 10.0]", `D:\cc-default>agy --model gemini-4-neon-high`}) {
		t.Fatalf("bare cmd.exe prompt must not be treated as ready agent TUI")
	}
	if !screenLooksLikeAgentTUIReady([]string{"Antigravity CLI 1.6.0", "> Auto mode: edits & safe commands auto-approved", "? for shortcuts"}) {
		t.Fatalf("expected Antigravity TUI screen detected as ready")
	}
}

func TestOrcaNativeScreenFormattingAndMilestoneFiltering(t *testing.T) {
	rawLines := []string{
		"",
		"  ",
		"> fix preview thumbnail missing",
		"",
		"",
		"",
		"○ Thought for 1m 13s (Initial assumption pointed toward layout file)",
		"● Explored 4 files (main.go, ui.js, styles.css, +1)",
		"● Used FastBatchSearch (Executed workspace search)",
		"... 36 more actions (14 reads, 2 commands, 1 subagent, 19 tools) ...",
		"○ Exploring 1 file (designs_http.py) (ctrl+o to expand)",
		"────────────────────────────────────────────",
		"> | ● Agent(research: Inspector) · Model Working · 12s | esc to cancel · 1 subagent(s)",
		"└ Tip: Use /cs to search in your codebase.",
		"",
	}

	screen := formatOrcaScreen(rawLines)
	if !strings.Contains(screen, "● Explored 4 files") || !strings.Contains(screen, "○ Exploring 1 file") {
		t.Fatalf("formatOrcaScreen lost semantic terminal lines:\n%s", screen)
	}
	if strings.Contains(screen, "\n\n\n") {
		t.Fatalf("formatOrcaScreen should collapse excessive consecutive blank lines:\n%q", screen)
	}

	for _, chrome := range []string{
		"└ Tip: Use /cs to search in your codebase.",
		"| ● Agent(research: Inspector) · Model Working · 4s | esc to cancel · 1 subagent(s)",
		"> | ● Agent(research: Inspector) · Model Initial inspection...",
		":: Working... 1s | > | esc to cancel auto",
		"────────────────────────────────",
	} {
		if !isOrcaFooterOrChrome(chrome) {
			t.Fatalf("expected isOrcaFooterOrChrome=true for %q", chrome)
		}
	}
	if isOrcaFooterOrChrome("● Explored 4 files (main.go)") {
		t.Fatalf("milestone line must NOT be classified as chrome")
	}

	act := extractOrcaCurrentActivity(rawLines)
	if !strings.HasPrefix(act, "Exploring 1 file (designs_http.py)") {
		t.Fatalf("expected clean current activity, got %q", act)
	}

	milestones := extractOrcaMilestones(rawLines)
	if len(milestones) != 2 {
		t.Fatalf("expected exactly 2 completed milestones (zero footer/spinner spam), got %d: %v", len(milestones), milestones)
	}
	if !strings.Contains(milestones[0], "Explored 4 files") || !strings.Contains(milestones[1], "Used FastBatchSearch") {
		t.Fatalf("unexpected milestones: %v", milestones)
	}

	// Valid terminal read JSON MUST parse cleanly even with string-encoded cursors ("279392") AND numeric cursors!
	validJSON := []byte(`{"id":"77153019","ok":true,"result":{"terminal":{"handle":"term_abc","status":"running","source":"screen","truncated":true,"limited":true,"oldestCursor":"279392","nextCursor":"281392","latestCursor":281392,"tail":["● Explored 1 file"]}}}`)
	resp, ok := parseOrcaTerminalReadResp(validJSON)
	if !ok || resp.Result.Terminal.Status != "running" || len(resp.Result.Terminal.Tail) != 1 ||
		!resp.Result.Terminal.OldestCursor.Valid || resp.Result.Terminal.OldestCursor.Value != 279392 ||
		!resp.Result.Terminal.LatestCursor.Valid || resp.Result.Terminal.LatestCursor.Value != 281392 {
		t.Fatalf("parseOrcaTerminalReadResp failed on valid JSON with string/int cursors: ok=%v resp=%+v", ok, resp)
	}
	if _, ok := parseOrcaTerminalReadResp([]byte(`{"id":"77153019","ok":true,"result":{"terminal":{"status":"runnin`)); ok {
		t.Fatalf("truncated JSON must not parse as valid")
	}
	if !isOrcaTerminalGoneErr("terminal_handle_stale: closed", nil) || isOrcaTerminalGoneErr("context deadline exceeded", nil) {
		t.Fatalf("isOrcaTerminalGoneErr classification mismatch")
	}

	// truncateMarkdown MUST preserve multi-line headings, lists, and tables intact
	md := "### 核心结论\n\n- 原因 1：缺少写入\n- 原因 2：过滤条件不匹配\n\n| 维度 | 旧版 | 新版 |\n| --- | --- | --- |\n| 口径 | 单选 | 多维 |"
	gotMd := truncateMarkdown(md, 16000)
	if gotMd != md || !strings.Contains(gotMd, "\n| 维度 |") {
		t.Fatalf("truncateMarkdown corrupted markdown structure: %q", gotMd)
	}

	// MergeOrcaScreenHistory MUST preserve scrolled-off earlier scrollback without duplicating bottom chrome!
	frame1 := strings.Join([]string{
		"> 分析为什么分类失效",
		"● Explored 4 files (main.go, label.java)",
		"核心结论：缺少自动打标逻辑。",
		"────────────────────────────────",
		">",
		"esc to cancel   auto · Gemini 4 Neon",
	}, "\n")
	frame2 := strings.Join([]string{
		"核心结论：缺少自动打标逻辑。",
		"> 所以推荐方案是什么",
		"● Called 2 MCP tools",
		"推荐方案：共享底层规则。",
		"────────────────────────────────",
		">",
		"? for shortcuts   auto · Gemini 4 Neon",
	}, "\n")
	merged := MergeOrcaScreenHistory(frame1, frame2)
	if !strings.Contains(merged, "> 分析为什么分类失效") || !strings.Contains(merged, "推荐方案：共享底层规则。") {
		t.Fatalf("MergeOrcaScreenHistory lost earlier or newer lines:\n%s", merged)
	}
	if strings.Count(merged, "核心结论：缺少自动打标逻辑。") != 1 {
		t.Fatalf("MergeOrcaScreenHistory duplicated overlap line:\n%s", merged)
	}
	if strings.Contains(merged, "esc to cancel") {
		t.Fatalf("MergeOrcaScreenHistory leaked stale footer chrome:\n%s", merged)
	}

	// cleanOrcaHistoryStreamLines MUST deduplicate repeated TUI spinner redraw blocks
	rep := []string{
		"1. 统一规则：基于提取器自动归类",
		"2. 增量写入并保护人工改标",
		"1. 统一规则：基于提取器自动归类",
		"2. 增量写入并保护人工改标",
		"3. 存量一次性回刷",
	}
	dedup := cleanOrcaHistoryStreamLines(rep)
	if strings.Count(strings.Join(dedup, "\n"), "1. 统一规则：基于提取器自动归类") != 1 || len(dedup) != 3 {
		t.Fatalf("cleanOrcaHistoryStreamLines failed to dedup redraw block: %#v", dedup)
	}

	// parseAgentTranscriptLines MUST parse Antigravity JSONL turns and stitch cleanly without duplicating live turn!
	tmpDir := t.TempDir()
	tp := filepath.Join(tmpDir, "transcript.jsonl")
	jsonl := strings.Join([]string{
		`{"type":"USER_INPUT","content":"<USER_REQUEST>\n第一轮问题：设计卡分类为什么失效？\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nignore"}`,
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_file"},{"name":"batch_search"}]}`,
		`{"type":"PLANNER_RESPONSE","content":"第一轮结论：生产开关未接入设计卡模块。"}`,
		`{"type":"USER_INPUT","content":"<USER_REQUEST>\n所以推荐方案是什么\n</USER_REQUEST>"}`,
		`{"type":"PLANNER_RESPONSE","content":"推荐方案：共享底层规则。"}`,
	}, "\n")
	if err := os.WriteFile(tp, []byte(jsonl), 0o600); err != nil {
		t.Fatal(err)
	}
	parsed := parseAgentTranscriptLines(context.Background(), tp)
	histStr := formatOrcaScreen(parsed)
	if !strings.Contains(histStr, "> 第一轮问题：设计卡分类为什么失效？") || !strings.Contains(histStr, "● Called 2 tool(s)") || !strings.Contains(histStr, "第一轮结论：生产开关未接入设计卡模块。") {
		t.Fatalf("parseAgentTranscriptLines missing expected turns:\n%s", histStr)
	}
	liveView := strings.Join([]string{
		"────────────────────────────────",
		"> 所以推荐方案是什么",
		"● Called 2 MCP tools",
		"推荐方案：共享底层规则。",
		"────────────────────────────────",
		"? for shortcuts   auto · Gemini 4 Neon",
	}, "\n")
	fullStitched := MergeOrcaScreenHistory(histStr, liveView)
	if !strings.Contains(fullStitched, "> 第一轮问题：设计卡分类为什么失效？") || strings.Count(fullStitched, "> 所以推荐方案是什么") != 1 {
		t.Fatalf("Transcript+Live stitch lost Turn 1 or duplicated Turn 2:\n%s", fullStitched)
	}
}

func TestParseOrcaTerminalQuestion(t *testing.T) {
	// 1. Live Antigravity/Claude multi-select Question 1/1 TUI with Write-in active
	lines := []string{
		"● Explored 2 files (agent-desktop/SKILL.md)",
		"? 「继续执行」请确认你希望我现在推进哪些动作？",
		"Question",
		"────────────────────────────────────────────────────────",
		"Question 1/1: 「继续执行」请确认你希望我现在推进哪些动作？",
		"  1. [ ] (Recommended) 产出 P001 物模型注册 SQL 脚本并修正 EnvDock 测试库别名（暂不写库）",
		"  2. [x] 直接在测试库 iot_core 注册 14 个 voice.* 物模型并更新 P001 快照",
		"  3. [ ] 通过桌面自动化（钉钉）发送这 4 份回复给邓俊、李立龙、邵德（外部群）和伍娟娟",
		"  4. [ ] 撰写 bffwand 实时语音通话详细设计文档（状态机、接口契约、表结构与配置）",
		"  5. [ ] 直接拉分支开始在 bffwand 编码实现语音通话服务端（家长→手表单向）",
		"> 6. Write-in...",
		"  Your answer:",
		"  enter Submit · esc Back",
		"esc to cancel                                          auto · Gemini 4 Neon · high",
	}
	pq := parseOrcaTerminalQuestion(lines, "")
	if !pq.HasInteractiveMenu || !pq.MultiSelect || !pq.InWriteInMode {
		t.Fatalf("expected interactive multi-select in write-in mode, got %+v", pq)
	}
	if pq.Title != "Orca 提问（Question 1/1）" || !strings.Contains(pq.Prompt, "请确认你希望我现在推进哪些动作") {
		t.Fatalf("unexpected title/prompt: %q / %q", pq.Title, pq.Prompt)
	}
	if len(pq.Options) != 5 {
		t.Fatalf("expected 5 real options (excluding Write-in...), got %d: %#v", len(pq.Options), pq.Options)
	}
	if pq.WriteInIndex != 6 || pq.CursorIndex != 6 || !pq.Checked[2] {
		t.Fatalf("unexpected indices/checked state: writeIn=%d cursor=%d checked=%+v", pq.WriteInIndex, pq.CursorIndex, pq.Checked)
	}

	// 2. Approval prompt with single-select numbered options
	appLines := []string{
		"Do you want to proceed with git push?",
		"❯ 1. Yes",
		"  2. Yes, allow all in this session",
		"  3. No",
		"↑/↓ Navigate · enter Submit",
	}
	pq2 := parseOrcaTerminalQuestion(appLines, "")
	if !pq2.HasInteractiveMenu || pq2.MultiSelect || !pq2.IsApproval || len(pq2.Options) != 3 || pq2.CursorIndex != 1 {
		t.Fatalf("unexpected approval parse: %+v", pq2)
	}

	// 3. Free-text waiting state with no numbered menu falls back to lastAssistantMsg (zero fake options)
	pq3 := parseOrcaTerminalQuestion([]string{"────────────────────────────────", "> "}, "请确认首期是否包含双向通话？")
	if pq3.HasInteractiveMenu || len(pq3.Options) != 0 || !strings.Contains(pq3.Prompt, "双向通话") {
		t.Fatalf("expected free-text fallback with 0 options, got %+v", pq3)
	}

	// 4. Finished assistant reply containing a numbered markdown list + idle `>` input prompt MUST NOT trigger waiting menu (prevents running<->review sound loop!)
	finishedProse := []string{
		"  本次主要调整",
		"  1. 补齐完整目录与 APP 侧变更清单表格",
		"  2. 所有接口补全入参表、返回值表与完整请求/响应示例（含 Allow CORS 说明）",
		"  3. 新增 4 张 APP 与服务端交互时序图",
		"  4. 彻底清理无关内容与服务端内部细节",
		"────────────────────────────────────────────────────────────────",
		">",
		"────────────────────────────────────────────────────────────────",
		"\ue0b6 🤖 Gemini 4 Neon (High) \ue0b4",
		"\ue0b6 ⏳ ●••••••••••• 97.0% 剩余 │ 🔄 重置: 4h 38m \ue0b4",
	}
	pq4 := parseOrcaTerminalQuestion(finishedProse, "已按要求重写并同步更新 APP 对接文档")
	if pq4.HasInteractiveMenu || len(pq4.Options) != 0 {
		t.Fatalf("finished prose numbered list with idle prompt must NOT be parsed as interactive menu, got %+v", pq4)
	}

	// 5. Numbered prose list without cursor/checkbox/nav-footer/header (even without idle `>` line) must NOT trigger menu
	proseOnly := []string{
		"  1. 第一步改动已完成",
		"  2. 第二步验证通过",
		"  3. Other notes",
	}
	pq5 := parseOrcaTerminalQuestion(proseOnly, "全部完成")
	if pq5.HasInteractiveMenu || len(pq5.Options) != 0 {
		t.Fatalf("plain numbered prose without TUI menu signals must NOT trigger menu, got %+v", pq5)
	}

	// 6. Claude Code idle prompt with `? for shortcuts` footer + markdown checklist MUST NOT trigger interactive menu
	claudeIdleWithCheckboxes := []string{
		"Checklist:",
		"  1. [x] Fix backend",
		"  2. [ ] Update docs",
		"────────────────────────────────",
		`❯ Try "refactor this function"`,
		"────────────────────────────────",
		"? for shortcuts",
	}
	pq6 := parseOrcaTerminalQuestion(claudeIdleWithCheckboxes, "Done")
	if pq6.HasInteractiveMenu || len(pq6.Options) != 0 {
		t.Fatalf("Claude idle prompt with `? for shortcuts` and markdown checklist must NOT trigger menu, got %+v", pq6)
	}

	// 7. Codex CLI idle prompt `› ` with numbered list MUST NOT trigger menu
	codexIdle := []string{
		"Summary:",
		"  1. Updated sync loop",
		"  2. Added unit tests",
		"› ",
		"100% context left",
	}
	pq7 := parseOrcaTerminalQuestion(codexIdle, "Summary done")
	if pq7.HasInteractiveMenu || len(pq7.Options) != 0 {
		t.Fatalf("Codex idle prompt with numbered list must NOT trigger menu, got %+v", pq7)
	}
}

func TestOrcaRebootRecoveryAndResumeCmdNormalization(t *testing.T) {
	// 1. Resume command normalization (Windows cmd /c wrapper vs direct CLI)
	gotClaude := normalizeOrcaResumeCommand(`cmd /d /s /c "cd /d ""D:\mywork\starhelm\dist"" && claude --resume ""9b17114e-35b6-4149-9505-9073bf34201c"""`)
	if gotClaude != `claude --resume "9b17114e-35b6-4149-9505-9073bf34201c"` {
		t.Fatalf("unexpected normalized claude resume cmd: %q", gotClaude)
	}
	gotAgy := normalizeOrcaResumeCommand(`agy --conversation "e1434ffb-d6f7-47be-9a74-b231d32dc035"`)
	if gotAgy != `agy --conversation "e1434ffb-d6f7-47be-9a74-b231d32dc035"` {
		t.Fatalf("unexpected normalized agy resume cmd: %q", gotAgy)
	}

	// 2. Stage 1 reboot handle rotation matching (PaneKey -> OrcaSessionID -> legacy Title)
	terms := []orcaTerminalListEntry{
		{Handle: "term_new_1", TabID: "tab1", LeafID: "leaf1", WorktreeID: "folder:w1"},
		{Handle: "term_new_2", TabID: "tab2", LeafID: "leaf2", WorktreeID: "folder:w1"},
		{Handle: "term_new_3", TabID: "tab3", LeafID: "leaf3", WorktreeID: "folder:w1"},
	}
	agentsList := []orcaAgentListEntry{
		{OrcaSessionID: "osid_1", Kind: "terminal", PaneKey: "tab1:leaf1", Title: "个人中心个人资料偶发无法加载", UpdatedAt: 100},
		{OrcaSessionID: "osid_2", Kind: "terminal", PaneKey: "tab2:leaf2", Title: "批处理：提供语音通话物模型接口定义 等 4 项", UpdatedAt: 200},
		{OrcaSessionID: "osid_3", Kind: "terminal", PaneKey: "tab3:leaf3", Title: "接入管理后台配置的审核阈值", UpdatedAt: 300},
	}

	// Match by durable PaneKey
	h, pk, osid, _, found, rebound := matchOrcaRecoveredTerminal(OrcaRecoveryRequest{
		SessionID:   "term_old_dead",
		OrcaPaneKey: "tab1:leaf1",
	}, terms, agentsList)
	if !found || !rebound || h != "term_new_1" || pk != "tab1:leaf1" || osid != "osid_1" {
		t.Fatalf("PaneKey rebind failed: h=%s pk=%s osid=%s found=%v rebound=%v", h, pk, osid, found, rebound)
	}

	// Match by durable OrcaSessionID
	h, _, _, _, found, rebound = matchOrcaRecoveredTerminal(OrcaRecoveryRequest{
		SessionID:     "term_old_dead_2",
		OrcaSessionID: "osid_2",
	}, terms, agentsList)
	if !found || !rebound || h != "term_new_2" {
		t.Fatalf("OrcaSessionID rebind failed: h=%s found=%v rebound=%v", h, found, rebound)
	}

	// Match legacy task (pre-v0.1.12 without PaneKey/OrcaSessionID) by exact tab Title, respecting UsedHandles
	h, pk, osid, _, found, rebound = matchOrcaRecoveredTerminal(OrcaRecoveryRequest{
		SessionID:   "term_old_dead_3",
		TaskTitle:   "接入管理后台配置的审核阈值",
		UsedHandles: map[string]bool{"term_new_1": true},
	}, terms, agentsList)
	if !found || !rebound || h != "term_new_3" || pk != "tab3:leaf3" || osid != "osid_3" {
		t.Fatalf("Title rebind failed: h=%s pk=%s osid=%s found=%v rebound=%v", h, pk, osid, found, rebound)
	}

	// Stage 1b.5: Match live Orca terminal by conversation UUID embedded in terminal Title (even when agent sessionId is empty!)
	agyTerms := []orcaTerminalListEntry{
		{
			Handle:     "term_agy_live",
			TabID:      "tab_agy",
			LeafID:     "leaf_agy",
			WorktreeID: "folder:w1",
			Title:      `C:\WINDOWS\SYSTEM32\cmd.exe - agy --dangerously-skip-permissions --conversation "b60121dd-03b6-476f-be4d-59dde4921a99"`,
		},
	}
	agyAgents := []orcaAgentListEntry{
		{OrcaSessionID: "", Kind: "terminal", PaneKey: "tab_agy:leaf_agy", Title: "oona-设计卡款式归类失效了", State: "done", UpdatedAt: 400},
	}
	h, pk, _, _, found, rebound = matchOrcaRecoveredTerminal(OrcaRecoveryRequest{
		SessionID:     "term_old_gone",
		TaskTitle:     "oona-设计卡款式归类失效了",
		OrcaResumeCmd: `agy --conversation "b60121dd-03b6-476f-be4d-59dde4921a99"`,
	}, agyTerms, agyAgents)
	if !found || !rebound || h != "term_agy_live" || pk != "tab_agy:leaf_agy" {
		t.Fatalf("Stage 1b.5 conversation-UUID rebind failed: h=%s pk=%s found=%v rebound=%v", h, pk, found, rebound)
	}

	// Stage 1c: Match agy terminal with empty OrcaSessionID but explicit State != "" by exact Title
	agyRenamedTerms := []orcaTerminalListEntry{
		{Handle: "term_agy_renamed", TabID: "tab_agy", LeafID: "leaf_agy", WorktreeID: "folder:w1", Title: "oona-设计卡款式归类失效了"},
	}
	h, pk, _, _, found, rebound = matchOrcaRecoveredTerminal(OrcaRecoveryRequest{
		SessionID: "term_old_gone",
		TaskTitle: "oona-设计卡款式归类失效了",
	}, agyRenamedTerms, agyAgents)
	if !found || !rebound || h != "term_agy_renamed" || pk != "tab_agy:leaf_agy" {
		t.Fatalf("Stage 1c agy null-sessionId title rebind failed: h=%s pk=%s found=%v rebound=%v", h, pk, found, rebound)
	}

	// Internal triage prompt filter (including DingTalk realtime todo recorder)
	if !isStarHelmInternalSearchTitle("你是星舵（StarHelm）的钉钉待办智能判定与闭环引擎") {
		t.Fatalf("expected StarHelm triage prompt to be filtered out")
	}
	if !isStarHelmInternalSearchTitle("钉钉@事件 · 实时待办记录器") {
		t.Fatalf("expected DingTalk realtime todo recorder title to be filtered out")
	}

	// Stage 1c safety guards: ExactOnly, contradicting OrcaSessionID/WorktreeID/convID, and short title rejection
	if h, _, _, _, ok, _ := matchOrcaRecoveredTerminal(OrcaRecoveryRequest{
		SessionID: "term_old_gone",
		TaskTitle: "oona-设计卡款式归类失效了",
		ExactOnly: true,
	}, agyRenamedTerms, agyAgents); ok || h != "" {
		t.Fatalf("ExactOnly=true must NOT fuzzy-match by Title, got h=%q", h)
	}
	if h, _, _, _, ok, _ := matchOrcaRecoveredTerminal(OrcaRecoveryRequest{
		SessionID:     "term_old_gone",
		TaskTitle:     "oona-设计卡款式归类失效了",
		OrcaSessionID: "osid_different",
	}, agyRenamedTerms, []orcaAgentListEntry{
		{OrcaSessionID: "osid_other_task", Kind: "terminal", PaneKey: "tab_agy:leaf_agy", Title: "oona-设计卡款式归类失效了", State: "done", UpdatedAt: 400},
	}); ok || h != "" {
		t.Fatalf("Stage 1c must reject contradicting OrcaSessionID, got h=%q", h)
	}
	if h, _, _, _, ok, _ := matchOrcaRecoveredTerminal(OrcaRecoveryRequest{
		SessionID:      "term_old_gone",
		TaskTitle:      "oona-设计卡款式归类失效了",
		OrcaWorktreeID: "folder:w2",
	}, agyRenamedTerms, agyAgents); ok || h != "" {
		t.Fatalf("Stage 1c must reject contradicting WorktreeID, got h=%q", h)
	}
	if h, _, _, _, ok, _ := matchOrcaRecoveredTerminal(OrcaRecoveryRequest{
		SessionID: "term_old_gone",
		TaskTitle: "修复",
	}, []orcaTerminalListEntry{{Handle: "term_short", TabID: "ts", LeafID: "ls"}}, []orcaAgentListEntry{
		{Kind: "terminal", PaneKey: "ts:ls", Title: "修复线上支付超时和订单重复扣款", State: "done", UpdatedAt: 500},
	}); ok || h != "" {
		t.Fatalf("Stage 1c must reject short prefix title match (<8 runes), got h=%q", h)
	}

	// extractOrcaResumeConversationID: handles codex --cd/-C/--config/-p and claude -r= while rejecting paths/flags
	if cid := extractOrcaResumeConversationID(`codex resume --cd "D:\mywork\app" -c sandbox_mode=workspace-write "019d3e11-dead-beef-cafe-1234567890ab"`); cid != "019d3e11-dead-beef-cafe-1234567890ab" {
		t.Fatalf("extractOrcaResumeConversationID(codex with --cd/-c) = %q", cid)
	}
	if cid := extractOrcaResumeConversationID(`claude -r=9b17114e-35b6-4149-9505-9073bf34201c`); cid != "9b17114e-35b6-4149-9505-9073bf34201c" {
		t.Fatalf("extractOrcaResumeConversationID(claude -r=) = %q", cid)
	}
	if isValidResumeSessionToken(`D:\mywork\app`) || isValidResumeSessionToken(`foo=bar`) {
		t.Fatalf("isValidResumeSessionToken must reject paths and key=value tokens")
	}

	// pickBestOrcaSearchResumeCmd: rejects DingTalk triage snippet hijack & picks true title+cwd hit while honoring usedConvIDs
	hits := []orcaSearchHit{
		{
			Agent:         "claude",
			SessionID:     "dingtalk-triage-uuid",
			Title:         "钉钉@事件 · 实时待办记录器",
			Cwd:           `D:\mywork`,
			ResumeCommand: `claude --resume "dingtalk-triage-uuid"`,
			Evidence:      orcaSearchEvidence{Snippet: `提到 oona-设计卡款式归类失效了`},
		},
		{
			Agent:         "claude",
			SessionID:     "random-mention-uuid",
			Title:         "周报汇总与项目排期",
			Cwd:           `D:\other`,
			ResumeCommand: `claude --resume "random-mention-uuid"`,
			Evidence:      orcaSearchEvidence{Snippet: `本周跟踪了 oona-设计卡款式归类失效了 进展`},
		},
		{
			Agent:         "agy",
			SessionID:     "real-agy-conv-uuid",
			Title:         "oona-设计卡款式归类失效了",
			Cwd:           `D:\赢他科技`,
			ResumeCommand: `agy --conversation "real-agy-conv-uuid"`,
		},
	}
	gotBest := pickBestOrcaSearchResumeCmd(hits, "tsk_0cc4bba4", "oona-设计卡款式归类失效了", `D:\赢他科技`, nil)
	if gotBest != `agy --conversation "real-agy-conv-uuid"` {
		t.Fatalf("pickBestOrcaSearchResumeCmd = %q, want real agy conv", gotBest)
	}
	if blocked := pickBestOrcaSearchResumeCmd(hits, "tsk_0cc4bba4", "oona-设计卡款式归类失效了", `D:\赢他科技`, map[string]bool{"real-agy-conv-uuid": true}); blocked != "" {
		t.Fatalf("pickBestOrcaSearchResumeCmd must skip usedConvIDs, got %q", blocked)
	}

	// matchOrcaAgentStatus: must NOT fall back to unrelated sibling WorktreeID tab when TerminalHandle is known
	stCross := matchOrcaAgentStatus([]orcaAgentListEntry{
		{OrcaSessionID: "osid_sibling", Kind: "terminal", PaneKey: "tab_other:leaf_other", WorktreeID: "folder:w1", State: "done", UpdatedAt: 999},
	}, orcaLaunchInfo{
		TerminalHandle: "term_mine",
		PaneKey:        "tab_mine:leaf_mine",
		WorktreeID:     "folder:w1",
	})
	if stCross.Found {
		t.Fatalf("matchOrcaAgentStatus must NOT match sibling tab via WorktreeID when TerminalHandle is set, got %+v", stCross)
	}
}

func TestCleanOrcaHistoryStartupAndPSReadLineNoise(t *testing.T) {
	raw := []string{
		"Hey friend",
		"",
		"In an effort to grow oh-my-posh, the decision was made to no",
		"longer support the PowerShell module.",
		"https://ohmyposh.dev/docs/migrating",
		"❯agy '--dangerously-skip-permissions'agy '--dangerously-skip-permissions'agy '--dangerously-skip-permissions' '--conversation' 'dbae7490-dc3b-4fce-b040-8c5e3e2a81fe'",
		"",
		"     ▄▀▀▄",
		"    ▀▀▀▀▀▀",
		" Welcome to the Antigravity CLI. You are currently not signed in.",
		"",
		" ⣯",
		" ⣟",
		" ⡿",
		" Select login method:",
		" > 1. Google OAuth",
		"   2. Use a Google Cloud project",
		"",
		"     ▀▀▀▀▀▀       user@gmail.com",
		"    ▀▀▀▀▀▀▀▀      Gemini 4 Neon (High)",
		"   ▄▀▀    ▀▀▄     D:/赢他科技",
		"",
		"? for shortcutsGemini 4 Neon · high",
		"   ▄▀▀    ▀▀▄     D:/赢他科技[Pasted text #1 +56 lines]",
		"",
		"> 帮我排查线上接口超时问题",
		"● Explored 3 files (api.go, handler.go, router.go)",
	}

	cleaned := cleanOrcaHistoryStreamLines(raw)
	joined := strings.Join(cleaned, "\n")

	for _, unwanted := range []string{
		"oh-my-posh",
		"Hey friend",
		"dbae7490-dc3b-4fce-b040-8c5e3e2a81fe",
		"not signed in",
		"Select login method",
		"Google OAuth",
		"⣯",
		"⣟",
		"? for shortcuts",
		"[Pasted text #1",
	} {
		if strings.Contains(joined, unwanted) {
			t.Fatalf("expected startup noise %q to be stripped, got:\n%s", unwanted, joined)
		}
	}
	for _, required := range []string{
		"Gemini 4 Neon (High)",
		"> 帮我排查线上接口超时问题",
		"● Explored 3 files (api.go, handler.go, router.go)",
	} {
		if !strings.Contains(joined, required) {
			t.Fatalf("expected real content %q to be preserved, got:\n%s", required, joined)
		}
	}

	// Fallback when agent has not printed its banner yet: collapse repeated PSReadLine redraws to a single clean command.
	booting := collapsePSReadLineRedrawLine("❯agy '--dangerously-skip-permissions'agy '--dangerously-skip-permissions'agy '--dangerously-skip-permissions' '--conversation' 'dbae7490-dc3b-4fce-b040-8c5e3e2a81fe'")
	if booting != "❯ agy '--dangerously-skip-permissions'" {
		t.Fatalf("expected collapsed single command, got %q", booting)
	}

	// CleanOrcaStartupPreamble should also sanitize already-persisted SQLite screens idempotently.
	persisted := strings.Join(raw, "\n")
	sanitized := CleanOrcaStartupPreamble(persisted)
	if strings.Contains(sanitized, "oh-my-posh") || strings.Contains(sanitized, "dbae7490") || !strings.Contains(sanitized, "帮我排查线上接口超时问题") {
		t.Fatalf("CleanOrcaStartupPreamble failed:\n%s", sanitized)
	}
}

func TestResolveDesktopStationPathFindsOrcaInPATH(t *testing.T) {
	dir := t.TempDir()
	binName := "orca"
	if runtime.GOOS == "windows" {
		binName = "orca.exe"
	}
	fakePath := filepath.Join(dir, binName)
	if err := os.WriteFile(fakePath, []byte("stub"), 0o755); err != nil {
		t.Fatalf("write stub orca: %v", err)
	}
	t.Setenv("PATH", dir)
	got := ResolveDesktopStationPath(domain.StationOrca)
	if !strings.EqualFold(got, fakePath) {
		t.Fatalf("expected ResolveDesktopStationPath(StationOrca) to return %q, got %q", fakePath, got)
	}
}

func TestMergeOrcaScreenHistoryDeduplicatesLiveStepsChecklist(t *testing.T) {
	frame1 := strings.Join([]string{
		"> /test-defect-workflow 在iot_core上推进修复这个问题。解绑时踢掉旧连接。",
		`● Ran (git -C "D:\赢他科技\iot_core" ls-remote --symref origin HEAD)`,
		"⣿ 0/6 steps · Initial placement of configuration loading inside the constructor. Shifting",
		"initialization to a dedicated lifec",
		"y",
		"  ⎿  ● 核实规范、EMQX 能力与仓库状态",
		"     ○ 设计并实现解绑踢出 EMQX 连接",
		"     ○ 编写测试并完成本地构建自审",
		"     ○ 部署测试环境并核验 K8s 实例",
	}, "\n")
	frame2 := strings.Join([]string{
		`● Ran (git -C "D:\赢他科技\iot_core" ls-remote --symref origin HEAD)`,
		"⣾ 0/6 steps · Initial placement of configuration loading inside the constructor. Shifting",
		"initialization to a dedicated life█",
		"  ⎿  ● 核实规范、EMQX 能力与仓库状态",
		"     ○ 设计并实现解绑踢出 EMQX 连接",
		"     ○ 编写测试并完成本地构建自审",
		"     ○ 部署测试环境并核验 K8s 实例",
	}, "\n")
	frame3 := strings.Join([]string{
		`● Ran (git -C "D:\赢他科技\iot_core" ls-remote --symref origin HEAD)`,
		"⣷ 2/6 steps · Working...",
		"  ⎿  ✓ 核实规范、EMQX 能力与仓库状态",
		"     ✓ 设计并实现解绑踢出 EMQX 连接",
		"     ● 编写测试并完成本地构建自审",
		"     ○ 部署测试环境并核验 K8s 实例",
	}, "\n")

	merged := MergeOrcaScreenHistory(frame1, frame2)
	merged = MergeOrcaScreenHistory(merged, frame3)
	if cnt := strings.Count(merged, "● Ran (git -C"); cnt != 1 {
		t.Fatalf("expected ● Ran anchor once, got %d:\n%s", cnt, merged)
	}
	if cnt := strings.Count(merged, "部署测试环境并核验 K8s 实例"); cnt != 1 {
		t.Fatalf("expected checklist rendered once without duplication, got %d:\n%s", cnt, merged)
	}
	if !strings.Contains(merged, "⣷ 2/6 steps · Working...") || !strings.Contains(merged, "> /test-defect-workflow") {
		t.Fatalf("expected prompt and latest live checklist preserved, got:\n%s", merged)
	}

	// Self-heal already-duplicated persisted SQLite screens via CleanOrcaStartupPreamble.
	polluted := frame1 + "\n" + frame2 + "\n" + frame3
	healed := CleanOrcaStartupPreamble(polluted)
	if cnt := strings.Count(healed, "● Ran (git -C"); cnt != 1 {
		t.Fatalf("expected CleanOrcaStartupPreamble to collapse duplicate ● Ran blocks to 1, got %d:\n%s", cnt, healed)
	}
	if cnt := strings.Count(healed, "部署测试环境并核验 K8s 实例"); cnt != 1 {
		t.Fatalf("expected CleanOrcaStartupPreamble to collapse duplicate checklists to 1, got %d:\n%s", cnt, healed)
	}

	// Clean normal screen without startup noise or duplicate checklists should return verbatim (fast-path).
	normal := "❯ 正常用户输入\n● Explored 2 files\n已完成分析。"
	if got := CleanOrcaStartupPreamble(normal); got != normal {
		t.Fatalf("expected CleanOrcaStartupPreamble fast-path to preserve clean screen verbatim, got %q", got)
	}
}

func TestSplitAndMergeOrcaScreenStripsUnsentBottomInputBoxDraft(t *testing.T) {
	rule := strings.Repeat("─", 80)
	frame1 := strings.Join([]string{
		"> 还有你看下设计稿，看下是不是漏了社区看板这个页面。",
		"● Called 2 MCP tools (magpie/dbx__dbx_execute_query ×2)",
		"1. From OONA 菜单顺序已调整完成",
		"  ──────",
		"2. 关于「社区看板」：请确认两件事，我马上改并上线：",
		rule,
		"> 经确认现在的Want this 意向 合并到了社区看板里了。",
		"  1.可以，按照最新的设计稿来",
		rule,
		"                                                        auto · Gemini 4 Neon · high",
		"\ue0b6 🤖 Gemini 4 Neon (High) \ue0b4",
	}, "\n")
	frame2 := strings.Join([]string{
		"> 还有你看下设计稿，看下是不是漏了社区看板这个页面。",
		"● Called 2 MCP tools (magpie/dbx__dbx_execute_query ×2)",
		"1. From OONA 菜单顺序已调整完成",
		"  ──────",
		"2. 关于「社区看板」：请确认两件事，我马上改并上线：",
		rule,
		"> 经确认现在的Want this 意向 合并到了社区看板里了。",
		"  1.可以，按照最新的设计稿来",
		"  2.",
		rule,
		"                                                        auto · Gemini 4 Neon · high",
		"\ue0b6 🤖 Gemini 4 Neon (High) \ue0b4",
	}, "\n")

	main1, footer1 := splitOrcaScreenFooter(strings.Split(frame1, "\n"))
	joinedMain1 := strings.Join(main1, "\n")
	if strings.Contains(joinedMain1, "经确认现在的Want this") {
		t.Fatalf("expected unsent input-box draft stripped into footer, got main:\n%s", joinedMain1)
	}
	if !strings.Contains(joinedMain1, "还有你看下设计稿") || !strings.Contains(joinedMain1, "2. 关于「社区看板」") {
		t.Fatalf("expected sent prompt and assistant reply preserved in main, got:\n%s", joinedMain1)
	}
	if !strings.Contains(strings.Join(footer1, "\n"), "经确认现在的Want this") {
		t.Fatalf("expected input-box draft retained in footer slice")
	}

	// Typing more draft lines across polls must never duplicate the unsent draft in merged history.
	merged := MergeOrcaScreenHistory(frame1, frame2)
	if cnt := strings.Count(merged, "经确认现在的Want this"); cnt != 1 {
		t.Fatalf("expected at most 1 live footer copy of unsent draft, got %d:\n%s", cnt, merged)
	}
	if act := extractOrcaCurrentActivity(strings.Split(frame2, "\n")); strings.Contains(act, "2.") && !strings.Contains(act, "社区看板") {
		t.Fatalf("expected sidebar activity to ignore unsent draft line '2.', got %q", act)
	}
}

func TestMergeAndCleanOrcaScreenDeduplicatesBlinkingTimerLines(t *testing.T) {
	rule := strings.Repeat("─", 80)
	timerLine := "● Scheduling 1 timer (35s: 检查云效流水线 5329764 (pipelineRunId=39)) (ctrl+o to expand)"
	polluted := strings.Join([]string{
		"● Called 3 MCP tools (magpie/dbx__dbx_execute_query ×2)",
		timerLine,
		timerLine,
		timerLine + "tool..",
		"●",
		strings.Replace(timerLine, "● ", "○ ", 1),
		"",
		strings.Replace(timerLine, "● ", "○ ", 1) + "Scheduling...",
		"○ Thought for 10s",
		rule,
		">",
		rule,
		"  ● [22:31:28] 35s timer running",
		rule,
		"esc to cancel  auto · Gemini 4 Neon · high",
	}, "\n")

	healed := CleanOrcaStartupPreamble(polluted)
	if cnt := strings.Count(healed, "Scheduling 1 timer"); cnt != 1 {
		t.Fatalf("expected blinking timer line collapsed to 1 copy, got %d:\n%s", cnt, healed)
	}
	if strings.Contains(healed, "expand)tool..") || strings.Contains(healed, "expand)Scheduling...") {
		t.Fatalf("expected trailing ConPTY cursor garbage stripped, got:\n%s", healed)
	}

	// Verify footer splitter peels `● [22:31:28] 35s timer running` and empty input box cleanly
	mainLines, _ := splitOrcaScreenFooter(strings.Split(healed, "\n"))
	joinedMain := strings.Join(mainLines, "\n")
	if strings.Contains(joinedMain, "timer running") {
		t.Fatalf("expected live timer running bar stripped into footer, got main:\n%s", joinedMain)
	}

	// Verify MergeOrcaScreenHistory matches blinking `●` <-> `○` anchor without appending duplicates
	f1 := strings.Join([]string{
		"● Called 3 MCP tools",
		timerLine,
		rule, ">", rule, "  ● [22:31:28] 35s timer running",
	}, "\n")
	f2 := strings.Join([]string{
		"● Called 3 MCP tools",
		strings.Replace(timerLine, "● ", "○ ", 1) + "ling M",
		rule, ">", rule, "  ● [22:31:29] 35s timer running",
	}, "\n")
	merged := MergeOrcaScreenHistory(f1, f2)
	if cnt := strings.Count(merged, "Scheduling 1 timer"); cnt != 1 {
		t.Fatalf("expected MergeOrcaScreenHistory to keep 1 blinking timer line, got %d:\n%s", cnt, merged)
	}

	// Verify multi-line wrapped background shell task below the empty `>` input box is stripped cleanly into footer
	wrappedBg := []string{
		"● Called 52 tool(s) (update_steps×5, run_command×7)",
		rule,
		">",
		rule,
		`  ● [19:00:12] $wt = 'C:\Users\27083\AppData\Local\StarHelm\Data\tasks\loc_5dbdd1cb\worktree'; mvn -f "$wt\pom.xml" test "-`,
		`  Dsurefire.failIfNoSpecifiedTests=false" "-Dtest=ApolloTe... running`,
		rule,
		"esc to cancel  ? for shortcuts                  auto · Gemini 4 Neon · high · 1 task(s) · /tasks",
	}
	m2, ft2 := splitOrcaScreenFooter(wrappedBg)
	jMain2 := strings.Join(m2, "\n")
	jFt2 := strings.Join(ft2, "\n")
	if strings.Contains(jMain2, ">") || strings.Contains(jMain2, "19:00:12") || strings.Contains(jMain2, "ApolloTe") {
		t.Fatalf("expected empty input box and wrapped background task stripped from mainLines, got:\n%s", jMain2)
	}
	if !strings.Contains(jFt2, "19:00:12") || !strings.Contains(jFt2, "ApolloTe") {
		t.Fatalf("expected wrapped background task preserved in footerLines, got:\n%s", jFt2)
	}
}

func TestMergeOrcaScreenPreservesHistoryOnScrolledUpViewportAndTranscriptMatch(t *testing.T) {
	rule := strings.Repeat("─", 80)
	// Simulate 40 lines of accumulated Turn 1..3 history
	var fullLines []string
	fullLines = append(fullLines,
		"> 请核查全部 12 个页面与设计稿一致",
		"● Explored 12 files (oona-web)",
		"最终比对结论：全部在用页面（9 个 v1.2.0 主页面 + 3 个 12/01 更新页面）一致。",
		"社区看板 │ PASS │ 一体化页头与三段合一看板核验通过",
		"运营笔记 │ PASS │ 单行筛选栏与官方发帖管理核验通过",
	)
	for i := 1; i <= 25; i++ {
		fullLines = append(fullLines, fmt.Sprintf("后续推进步骤 #%02d：完成测试环境部署与接口实测验证", i))
	}
	fullLines = append(fullLines,
		"> 去掉的菜单，相关代码是否也去掉了。",
		"结论：目前只去掉了 OONA 的数据库菜单项以及社区看板里的跳转入口。",
		rule, ">", rule, "? for shortcuts  auto · Gemini 4 Neon · high",
	)
	prevFull := strings.Join(fullLines, "\n")

	// Now user scrolls UP inside Orca Desktop, so `--screen` only returns the earlier 4 lines + live statusline!
	scrolledUp := strings.Join([]string{
		"最终比对结论：全部在用页面（9 个 v1.2.0 主页面 + 3 个 12/01 更新页面）一致。",
		"社区看板 │ PASS │ 一体化页头与三段合一看板核验通过",
		"运营笔记 │ PASS │ 单行筛选栏与官方发帖管理核验通过",
		rule, ">", rule, "\ue0b6 🤖 Gemini 4 Neon (High) \ue0b4",
	}, "\n")

	merged := MergeOrcaScreenHistory(prevFull, scrolledUp)
	if !strings.Contains(merged, "去掉的菜单，相关代码是否也去掉了。") || !strings.Contains(merged, "后续推进步骤 #25") {
		t.Fatalf("scrolled-up viewport truncated newer history!\n%s", merged)
	}
	if cnt := strings.Count(merged, "社区看板 │ PASS"); cnt != 1 {
		t.Fatalf("scrolled-up viewport duplicated earlier lines (%d copies)!\n%s", cnt, merged)
	}

	// Verify combineOrcaTranscriptWithLiveFrame keeps Turn 1..N markdown transcript intact without duplicating scrolled-up rendered table
	mdTranscript := strings.Join([]string{
		"> 任务：《批处理：测试任务》。请阅读并执行：C:\\Data\\tasks\\batch_bf4d6e48\\prompt.md",
		"**最终比对结论：全部在用页面（9 个 v1.2.0 主页面 + 3 个 12/01 更新页面）一致。**",
		"| 社区看板 | PASS | 一体化页头与三段合一看板核验通过 |",
		"> 去掉的菜单，相关代码是否也去掉了。",
		"结论：目前只去掉了 OONA 的数据库菜单项以及社区看板里的跳转入口。",
	}, "\n")
	combined := combineOrcaTranscriptWithLiveFrame(mdTranscript, scrolledUp)
	if !strings.Contains(combined, "去掉的菜单，相关代码是否也去掉了。") {
		t.Fatalf("combineOrcaTranscriptWithLiveFrame lost latest turn:\n%s", combined)
	}
	if cnt := strings.Count(combined, "最终比对结论"); cnt != 1 {
		t.Fatalf("combineOrcaTranscriptWithLiveFrame duplicated scrolled-up table (%d copies):\n%s", cnt, combined)
	}
	if !strings.Contains(combined, "Gemini 4 Neon") {
		t.Fatalf("combineOrcaTranscriptWithLiveFrame dropped live status footer:\n%s", combined)
	}

	// Verify transcriptOwnedByTaskID accepts real worker transcript and rejects unrelated chats mentioning the ID
	dir := t.TempDir()
	workerFile := filepath.Join(dir, "transcript.jsonl")
	workerFull := filepath.Join(dir, "transcript_full.jsonl")
	_ = os.WriteFile(workerFile, []byte(`{"type":"USER_INPUT","content":"请阅读并执行：C:\\Data\\tasks\\batch_bf4d6e48\\brief.md"}`+"\n"), 0o644)
	_ = os.WriteFile(workerFull, []byte(`{"type":"USER_INPUT","content":"请阅读并执行：C:\\Data\\tasks\\batch_bf4d6e48\\brief.md"}`+"\n"), 0o644)
	unrelatedFile := filepath.Join(dir, "other.jsonl")
	_ = os.WriteFile(unrelatedFile, []byte(`{"type":"USER_INPUT","content":"这是另一个对话"}`+"\n"), 0o644)

	if !transcriptOwnedByTaskID(workerFile, "", "batch_bf4d6e48") {
		t.Fatalf("expected workerFile to match taskID batch_bf4d6e48")
	}
	if transcriptOwnedByTaskID(unrelatedFile, "开发对话提到 batch_bf4d6e48", "batch_bf4d6e48") {
		t.Fatalf("expected unrelated conversation merely mentioning batch_bf4d6e48 NOT to match as owner")
	}
	if got := upgradeToFullTranscriptPath(workerFile); got != workerFull {
		t.Fatalf("expected upgradeToFullTranscriptPath -> %q, got %q", workerFull, got)
	}
	if !transcriptOwnedByDifferentTask(workerFile, "", "dt_brandnew99") {
		t.Fatalf("expected workerFile belonging to batch_bf4d6e48 to be rejected for dt_brandnew99")
	}
	if transcriptOwnedByDifferentTask(workerFile, "", "batch_bf4d6e48") {
		t.Fatalf("expected workerFile NOT to be flagged as different task for its own owner batch_bf4d6e48")
	}
	splash := strings.Join([]string{
		"Antigravity CLI 1.5.21",
		"fzx1623447144@gmail.com",
		"D:/赢他科技",
		"Gemini 4 Neon (High)",
	}, "\n")
	if anchors := extractOrcaSearchAnchors(splash); len(anchors) != 0 {
		t.Fatalf("expected boot splash lines NOT to produce fuzzy search anchors, got %#v", anchors)
	}
}

func TestOrcaTerminalRenderingIntegrityAndFenceSafety(t *testing.T) {
	rule := strings.Repeat("─", 60)

	// 1. Mid-fence splice: Markdown transcript has ```java ... ```, live TUI starts at the code line without closing ```
	prevMd := strings.Join([]string{
		"> 为什么1.2.0版本服务端要改这个？",
		"2. 为什么文档写成了 post_id",
		"     ```java",
		`     ToggleRequest(@JsonProperty("post_id") String postId, @JsonProperty("id") String id)`,
		"     ```",
		"   - 结论如上。",
	}, "\n")
	liveTUI := strings.Join([]string{
		`     ToggleRequest(@JsonProperty("post_id") String postId, @JsonProperty("id") String id)`,
		"• 补充 device_id / platform 参数说明时参考了 ToggleRequest",
		rule,
		"> 这种兼容没有意义，id语义明确。",
		"▸ Thought for 17s, 622 tokens",
		"同意，对外一直用 id。",
		rule, ">", rule, "\ue0b6 🤖 Gemini 4 Neon (High) \ue0b4",
	}, "\n")
	merged := MergeOrcaScreenHistory(prevMd, liveTUI)
	if open, _, _ := orcaOpenFenceState(strings.Split(merged, "\n")); open {
		t.Fatalf("MergeOrcaScreenHistory left an unclosed code fence that swallows subsequent turns!\n%s", merged)
	}
	if !strings.Contains(merged, "同意，对外一直用 id。") {
		t.Fatalf("MergeOrcaScreenHistory dropped newer turn after fence closure!\n%s", merged)
	}

	// 2. Transient empty newMain frame (footer-only) MUST NOT wipe accumulated scrollback
	footerOnly := strings.Join([]string{
		rule, ">", rule, "\ue0b6 🤖 Gemini 4 Neon (High) \ue0b4",
	}, "\n")
	kept := MergeOrcaScreenHistory(merged, footerOnly)
	if !strings.Contains(kept, "为什么1.2.0版本服务端要改这个？") || !strings.Contains(kept, "同意，对外一直用 id。") {
		t.Fatalf("footer-only transient frame wiped accumulated scrollback!\n%s", kept)
	}

	// 3. Assistant Markdown blockquotes converted to `│ ` (not blue user prompt `> `), while code blocks keep `> ` intact
	mdReply := strings.Join([]string{
		"### 群内可直接回复的参考文案",
		"> @陈念鹏 @Protea 排查定位清楚了：",
		">",
		"> 报错原因是**入参字段名不一致**。",
		"```sh",
		"> echo ok",
		"```",
	}, "\n")
	fmtLines := formatAssistantTranscriptLines(mdReply)
	joinedFmt := strings.Join(fmtLines, "\n")
	if strings.Contains(joinedFmt, "\n> @陈念鹏") || strings.Contains(joinedFmt, "\n>\n") {
		t.Fatalf("assistant Markdown blockquote leaked raw `> ` prefix!\n%s", joinedFmt)
	}
	if !strings.Contains(joinedFmt, "│ @陈念鹏 @Protea 排查定位清楚了：") || !strings.Contains(joinedFmt, "\n> echo ok\n") {
		t.Fatalf("expected `│ ` for prose quote and preserved `> echo ok` inside fenced code:\n%s", joinedFmt)
	}

	// 4. combineOrcaTranscriptWithLiveFrame preserves genuinely newer streaming lines while NOT duplicating covered lines
	hist := strings.Join([]string{
		"> 排查点赞报错",
		"- 底层 community 同时声明了 post_id 和 id",
		"- 结论：bffoona 入口层一直只认 id",
	}, "\n")
	liveNext := strings.Join([]string{
		"• 底层 community 同时声明了 post_id 和 id",
		"• 结论：bffoona 入口层一直只认 id",
		"   Generating...",
		"> 纠正文档错误",
		"已更正文档并同步到笔记镜像。",
		rule, ">", rule, "\ue0b6 🤖 Gemini 4 Neon (High) \ue0b4",
	}, "\n")
	stitched := combineOrcaTranscriptWithLiveFrame(hist, liveNext)
	if !strings.Contains(stitched, "已更正文档并同步到笔记镜像。") {
		t.Fatalf("combineOrcaTranscriptWithLiveFrame dropped newer live turn!\n%s", stitched)
	}
	if strings.Contains(stitched, "Generating...") {
		t.Fatalf("combineOrcaTranscriptWithLiveFrame leaked transient Generating... spinner!\n%s", stitched)
	}
	if cnt := strings.Count(stitched, "bffoona 入口层一直只认 id"); cnt != 1 {
		t.Fatalf("combineOrcaTranscriptWithLiveFrame duplicated covered line (%d copies)!\n%s", cnt, stitched)
	}

	// 5. Markdown table separators and prose mentioning Tip:/working... must NOT be dropped as chrome
	if isOrcaFooterOrChrome("| --- | --- |") {
		t.Fatalf("Markdown table separator row falsely classified as footer/chrome")
	}
	if isOrcaFooterOrChrome("This helper handles ToolTip: rendering when background jobs are still working... in production.") {
		t.Fatalf("normal prose mentioning ToolTip:/working... falsely classified as footer/chrome")
	}
}

func TestOrcaNestedMarkdownFenceSafety(t *testing.T) {
	// 1. Real WTFP-1987 pattern: outer ```markdown containing indented ```json ... ``` blocks
	draftReply := strings.Join([]string{
		"### 四、建议云效评论草稿（WTFP-1987）",
		"",
		"> 以下草稿按联调需求整理：",
		"",
		"```markdown",
		"服务端已完成改动并部署至测试环境。",
		"",
		"### 2. 脱敏请求 / 响应样例",
		"- **提交新枚举请求**：",
		"  ```json",
		`  {"action":"submit","age_range":"14_17"}`,
		"  ```",
		"- **写后回包**：",
		"  ```json",
		`  {"code":0,"message":"ok"}`,
		"  ```",
		"> 备注：保留原值",
		"",
		"### 3. 兼容策略",
		"@陈念鹏 现在可以直接联调。",
		"```",
	}, "\n")
	fmtLines := formatAssistantTranscriptLines(draftReply)
	joined := strings.Join(fmtLines, "\n")

	// Must NOT append a spurious duplicate closing ``` at the end!
	if strings.HasSuffix(joined, "\n```\n```") {
		t.Fatalf("formatAssistantTranscriptLines appended spurious duplicate closing fence:\n%s", joined)
	}
	// Outer prose quote becomes `│ `, while quote inside nested ```markdown remains raw `> `
	if !strings.Contains(joined, "│ 以下草稿按联调需求整理：") {
		t.Fatalf("expected outer prose quote to convert to `│ `:\n%s", joined)
	}
	if !strings.Contains(joined, "\n> 备注：保留原值\n") {
		t.Fatalf("expected quote inside ```markdown block to stay raw `> `:\n%s", joined)
	}
	if open, _, _ := orcaOpenFenceState(fmtLines); open {
		t.Fatalf("expected balanced outer fence state after nested ```json blocks, got open=true:\n%s", joined)
	}

	// 2. Unindented nested ```json inside ```markdown
	unindented := []string{
		"```markdown",
		"标题",
		"```json",
		`{"ok":true}`,
		"```",
		"结尾",
		"```",
	}
	if open, _, _ := orcaOpenFenceState(unindented); open {
		t.Fatalf("expected unindented nested ```json inside ```markdown to be balanced")
	}

	// 3. Unclosed outer ```go followed by an independent ```json ... ``` must NOT stay open
	unclosedOuter := []string{
		"```go",
		"fmt.Println(1)",
		"```json",
		`{"ok":true}`,
		"```",
	}
	if open, _, _ := orcaOpenFenceState(unclosedOuter); open {
		t.Fatalf("expected unclosed outer ```go + standalone ```json ... ``` to close cleanly without swallowing rest")
	}

	// 4. Head truncation cutting right inside a nested ```json block inside ```markdown
	dropped := fmtLines[:10] // ends inside first ```json
	kept := fmtLines[10:]
	balanced := balanceHeadTruncatedFences(dropped, kept)
	if len(balanced) != 0 {
		t.Fatalf("expected balanceHeadTruncatedFences to skip past the outer ```markdown closer, got %#v", balanced)
	}

	// 5. spliceOrcaMainSafe across a mid-nested boundary does NOT inject extra closer
	spliced := spliceOrcaMainSafe(fmtLines[:10], fmtLines[10:])
	if len(spliced) != len(fmtLines) {
		t.Fatalf("expected spliceOrcaMainSafe not to inject extra closer when suffix closes outer fence; got len %d vs %d", len(spliced), len(fmtLines))
	}
}

func TestMergeOrcaScreenHealsBrailleWorkingSpinnerAndAppendsNewTail(t *testing.T) {
	rule := strings.Repeat("─", 80)
	// Exact regression for real production mismatch:
	// prevFull stalled mid-stream with a truncated line + Braille spinner ("⢿  Working..."),
	// "└ Tip: ...", stale input box + "esc to cancel", and a second stacked idle footer.
	prevFull := strings.Join([]string{
		"  1. 批注映射：用红箭头把现有的一级标签列标为设计快照标签，把二级标签列标为 AI 标签。",
		"  2. 结合现有页面：希望依托现有的「帖子数据」页面来承接标签查看与人工纠偏。",
		"  3. 增加作品预览：核对标签时能直接预览作品，对照画面判断标签和作品归属是否准确。",
		"  ──────",
		"  二、结合现有代码与方案的 4 点关键理解",
		"  1. 页面结合：覆盖“全量帖子”，而不只是存量清洗队列",
		"  • 现状：现有的「帖子数据」列表和详情抽屉是纯只读的，看不到多维美甲标签，也不能修改。",
		"  • 方案差异：现有底打标详细设计文档原本设计的是独立工作台，覆盖不到新版 App 正常发出的帖子。",
		"  • 结合价值：把作品预览和标签人工修改纳入「帖子数据」，让运营在一个入口核对标签。",
		"  2. 隐藏语义差异：现有的「一级标签 / 二级标签」其实是内容分类",
		"  • 列表上目前叫一级标签 / 二级标签，但底层字段其实是 primary_cat / secondary_cat。",
		"  • 真正给推荐和搜索用的美甲标签存在 cc_post_tag 表里（15 个维度、每帖多个标签），按来源分成三类：",
		"      • 设计快照标签（MACHINE）：从用户美甲设计快照自动算出的颜色、甲型、长度、质感、图案等客观标签；",
		"      • AI 标签（ALGO）：首图视觉审核/算法识别出的风格（style）等标签；",
		"      • 人工标签（MANUAL）：人工新增确认或排除的纠偏标签，带人工锁定（locked=1）。",
		"  • 因此在方案里要明确：如何调整「帖子数据」的列表列与筛选项（例如把“设计快",
		"⢿  Working...",
		"└ Tip: Use /btw to ask a question without breaking context.",
		rule,
		">",
		rule,
		"esc to cancel                                                              auto · Gemini 4 Neon · high",
		rule,
		">",
		rule,
		"\ue0b6 🤖 Gemini 4 Neon (High) \ue0b4",
	}, "\n")

	// Live final frame from Orca Desktop: overlaps on section 2, completes the truncated line,
	// and outputs sections 3, 4, and "三、等待您的进一步指示".
	liveFinal := strings.Join([]string{
		"  • 列表上目前叫一级标签 / 二级标签，但底层字段其实是 primary_cat / secondary_cat。",
		"  • 真正给推荐和搜索用的美甲标签存在 cc_post_tag 表里（15 个维度、每帖多个标签），按来源分成三类：",
		"      • 设计快照标签（MACHINE）：从用户美甲设计快照自动算出的颜色、甲型、长度、质感、图案等客观标签；",
		"      • AI 标签（ALGO）：首图视觉审核/算法识别出的风格（style）等标签；",
		"      • 人工标签（MANUAL）：人工新增确认或排除的纠偏标签，带人工锁定（locked=1）。",
		"  • 因此在方案里要明确：如何调整「帖子数据」的列表列与筛选项（例如把“设计快照标签”“AI 标签”和原“内容分类”区分开）。",
		"  3. 「作品预览」的两层含义",
		"  • 关联作品预览（核心）：通过 bffoona 内部接口展示该帖已绑定的美甲作品渲染原图及设计快照摘要。",
		"  • 快捷大图交互：在列表或抽屉内直接支持大图预览和快速切下一条，减少来回跳转。",
		"  4. 「标签人工修改」已有后端基础，主要补齐方案口径与后台接入",
		"  • community 侧的 AdminPostTagController 已经具备管理端查标与差量改标接口。",
		"  ──────",
		"  三、等待您的进一步指示",
		"  请确认以上需求理解是否符合预期，并告诉我下一步希望怎么推进：",
		"  1. 目标文档：是直接把上述要求修订进详细设计文档，还是先整理一版精简方案说明？",
		"  2. 如需继续完善方案：我会先按模块和您逐一确认两个产品口径，再落成正式方案。",
		rule,
		">",
		rule,
		"? for shortcuts                                                            auto · Gemini 4 Neon · high",
		"\ue0b6 🤖 Gemini 4 Neon (High) \ue0b4",
	}, "\n")

	merged := MergeOrcaScreenHistory(prevFull, liveFinal)
	for _, mustHave := range []string{
		"1. 批注映射：用红箭头把现有的一级标签列标为设计快照标签",
		"（例如把“设计快照标签”“AI 标签”和原“内容分类”区分开）",
		"3. 「作品预览」的两层含义",
		"4. 「标签人工修改」已有后端基础",
		"三、等待您的进一步指示",
		"2. 如需继续完善方案：我会先按模块和您逐一确认两个产品口径",
	} {
		if !strings.Contains(merged, mustHave) {
			t.Fatalf("merged screen missing expected content %q:\n%s", mustHave, merged)
		}
	}
	for _, mustNotHave := range []string{
		"Working...",
		"Use /btw to ask a question",
		"esc to cancel",
	} {
		if strings.Contains(merged, mustNotHave) {
			t.Fatalf("merged screen leaked stale streaming chrome %q:\n%s", mustNotHave, merged)
		}
	}
	if cnt := strings.Count(merged, "人工标签（MANUAL）"); cnt != 1 {
		t.Fatalf("expected overlap line once, got %d:\n%s", cnt, merged)
	}
	if cnt := strings.Count(merged, "Gemini 4 Neon (High)"); cnt != 1 {
		t.Fatalf("expected single live statusline footer, got %d:\n%s", cnt, merged)
	}
}

func TestOrcaInputBoxDirtyContentDetectsOSC7501Leak(t *testing.T) {
	rule := strings.Repeat("─", 80)
	leakedTail := []string{
		"Antigravity CLI 1.5.22",
		"Gemini 4 Neon (High)",
		rule,
		"> ]7501;?:states=idle,working,done,blocked,error:kinds=permission,question,auth",
		rule,
		"? for shortcuts                                         auto · Gemini 4 Neon · high",
	}
	dirty := orcaInputBoxDirtyContent(leakedTail)
	if !strings.Contains(dirty, "]7501;?:states=idle") || !isLikelyTerminalHandshakeLeak(dirty) {
		t.Fatalf("expected OSC 7501 leak to be detected, got dirty=%q", dirty)
	}

	cleanTail := []string{
		"Antigravity CLI 1.5.22",
		rule,
		"> Type a message...",
		rule,
		"? for shortcuts",
	}
	if got := orcaInputBoxDirtyContent(cleanTail); got != "" {
		t.Fatalf("placeholder must not be flagged as dirty input, got %q", got)
	}

	emptyTail := []string{
		"Antigravity CLI 1.5.22",
		rule,
		">",
		rule,
		"? for shortcuts",
	}
	if got := orcaInputBoxDirtyContent(emptyTail); got != "" {
		t.Fatalf("empty prompt must not be flagged as dirty input, got %q", got)
	}
}

func TestCleanAndMergeOrcaScreenEliminatesRepeatedBootLogosAndPartialPrompts(t *testing.T) {
	rule := strings.Repeat("─", 80)
	// Exact regression from real production `batch_d24792b0`: 6x repeated logo + progressive `> ]750` prompts
	polluted := strings.Join([]string{
		"⣷  ▄▀▀▄        Antigravity CLI 1.5.22",
		"     ▀▀▀▀▀▀       fzx1623447144@gmail.com",
		"    ▀▀▀▀▀▀▀▀      D:/赢他科技",
		"> ]750",
		"> ]7501;?:states=idle,working,done,blocked,error:kinds=permission,question,auth",
		"    ▀▀▀▀▀▀▀▀      Gemini 4 Neon (High)",
		"> ]7501;?:states=idle,working,done,blocked,error:kinds=permission,question,auth",
		" Gemini 4 Neon · high",
		"   ▄▀▀    ▀▀▄     D:/赢他科技auto ·",
		"> 任务：《批处理：OONA-后台-活动运营-banner管理》",
		"  项》。请阅读并执行：C:\\Data\\starhelm-prompt.md",
		"   ▄▀▀    ▀▀▄     D:/赢他科技",
		"> 任务：《批处理：OONA-后台-活动运营-banner管理》",
		"▄▀▀▄        Antigravity CLI 1.5.22",
		"     ▀▀▀▀▀▀       fzx1623447144@gmail.com (Google AI Ultra)",
		"    ▀▀▀▀▀▀▀▀      Gemini 4 Neon (High)",
		"   ▄▀▀    ▀▀▄     D:/赢他科技",
		"  ▄▀▀      ▀▀▄",
		rule,
		"> 任务：《批处理：OONA-后台-活动运营-banner管理》",
		"  项》。请阅读并执行：C:\\Data\\starhelm-prompt.md",
		"○ Thought for 30.7s (Initial review...)",
		"● Explored 8 files (starhelm-prompt.md, SKILL.md)",
		rule,
		">",
		rule,
		"esc to cancel                                         auto · Gemini 4 Neon · high",
	}, "\n")

	cleaned := CleanOrcaStartupPreamble(polluted)
	if cnt := strings.Count(cleaned, "Antigravity CLI 1.5.22"); cnt != 1 {
		t.Fatalf("expected exactly 1 boot banner after CleanOrcaStartupPreamble, got %d:\n%s", cnt, cleaned)
	}
	if cnt := strings.Count(cleaned, "> 任务：《批处理：OONA-后台-活动运营-banner管理》"); cnt != 1 {
		t.Fatalf("expected exactly 1 prompt after CleanOrcaStartupPreamble, got %d:\n%s", cnt, cleaned)
	}
	if strings.Contains(cleaned, "> ]750") || strings.Contains(cleaned, "D:/赢他科技auto ·") {
		t.Fatalf("partial boot redraw garbage leaked after CleanOrcaStartupPreamble:\n%s", cleaned)
	}
	if !strings.Contains(cleaned, "● Explored 8 files") || !strings.Contains(cleaned, "Google AI Ultra") {
		t.Fatalf("legitimate final banner or assistant output lost:\n%s", cleaned)
	}

	// Merging a fresh boot frame over an earlier partial boot frame must replace cleanly (1 banner, 1 prompt)
	boot1 := strings.Join([]string{
		"⣷  ▄▀▀▄        Antigravity CLI 1.5.22",
		"     ▀▀▀▀▀▀       fzx1623447144@gmail.com",
		"> ]750",
		rule, ">", rule,
	}, "\n")
	boot2 := strings.Join([]string{
		"▄▀▀▄        Antigravity CLI 1.5.22",
		"     ▀▀▀▀▀▀       fzx1623447144@gmail.com (Google AI Ultra)",
		"    ▀▀▀▀▀▀▀▀      Gemini 4 Neon (High)",
		"> 任务：《正常首轮提示词》",
		"● Explored 2 files",
		rule, ">", rule,
	}, "\n")
	merged := MergeOrcaScreenHistory(boot1, boot2)
	if cnt := strings.Count(merged, "Antigravity CLI 1.5.22"); cnt != 1 {
		t.Fatalf("MergeOrcaScreenHistory stacked duplicate boot banners (%d):\n%s", cnt, merged)
	}
	if strings.Contains(merged, "> ]750") || !strings.Contains(merged, "● Explored 2 files") {
		t.Fatalf("MergeOrcaScreenHistory did not replace partial boot frame cleanly:\n%s", merged)
	}
}

func TestMergeOrcaScreenHistoryWideningBoxTable(t *testing.T) {
	rule := strings.Repeat("─", 80)
	// Frame 1: table rendered at narrow column widths (33 cols) while Row 3 is half-streamed
	frame1 := strings.Join([]string{
		"  二、4 处实质性差异（为什么不能直接划等号）",
		"",
		"   对比维度                      │ 测试环境已上线的「标签核验」(/community/tagBackfill) │ 产品需求（基于「帖子数据」截图）                │ 实际影响",
		"",
		"   1. 覆盖的帖子范围（最大差异） │ 只收“缺设计快照的帖子”。后端                         │ 面向 社区 / 帖子数据 里的全量线上帖子（包括新版 │ 新版 App",
		"                                 │ DefaultPostDesignBackfillService                     │ App 正常发出的带作品快照帖子）。                │ 正常发的帖子根本不会出现在「标签核验」里。以后旧版淘汰、存量洗",
		"   2. 页面入口与融合方式         │ 独立的新菜单 社区 → 标签核验；现有的 社区 →          │ 截的是「帖子数据」页，明确提出“是不是可以和这个 │ 「帖子数据」里目前仍是只读的：列表的 一级标签/二级标签",
		"   3. 「作品预览」仍有两处盲区   │ ① 列表缩略图写了                                     │                                                 │",
		"                                 │ preview={false}（[tagBackfillColumns.tsx](file:///D: │                                                 │",
		rule,
		">",
		rule,
		"? for shortcuts                                         auto · Gemini 4 Neon · high",
	}, "\n")

	// Frame 2: Row 4 arrives, widening column 1 from 33 -> 37 cols & re-wrapping later columns,
	// while the header row scrolls 1 line off the top leaving `───┼───` as line 0.
	frame2 := strings.Join([]string{
		"  ───────────────────────────────────┼──────────────────────────────────────────────────────────────┼──────────────────────────────────────────────────┼────────────────────────────────────────────────────",
		"   1. 覆盖的帖子范围（最大差异）     │ 只收“缺设计快照的帖子”。后端                                 │ 面向 社区 / 帖子数据 里的全量线上帖子（包括新版  │ 新版 App",
		"                                     │ DefaultPostDesignBackfillService                             │ App 正常发出的带作品快照帖子）。                 │ 正常发的帖子根本不会出现在「标签核验」里。以后旧版",
		"                                     │ 在入队时明确跳过已有设计快照的帖子。                         │                                                  │ 淘汰、存量洗完后在「帖子数据」里改不了。",
		"   2. 页面入口与融合方式             │ 独立的新菜单 社区 → 标签核验；现有的 社区 →                  │ 截的是「帖子数据」页，明确提出“是不是可以和这个  │ 「帖子数据」里目前仍是只读的：列表的",
		"   3. 「作品预览」仍有两处盲区       │ ① 列表缩略图写了                                             │ “再加个作品预览，就很方便核对了”                 │ 在「帖子数据」里根本看不到关联的云端作品渲染图。",
		"                                     │ preview={false}（_worktrees/appmng-wtfp-1380/tagBackfill.tsx │                                                  │",
		"   4. 标签来源区分（设计快照 vs AI） │ 列表页不展示标签；抽屉左栏未区分来源。                       │ 截图里专门把两类标签拆开标为设计快照和 AI 标签。 │ 核对人员分不清标签来源。",
		"  ──────",
		"  三、结论与落地建议",
		rule,
		">",
		rule,
		"? for shortcuts                                         auto · Gemini 4 Neon · high",
	}, "\n")

	if !orcaScreensShareOverlap(frame1, frame2) {
		t.Fatalf("orcaScreensShareOverlap returned false for in-place column-widened table (would falsely trigger raw --cursor dump!)")
	}

	merged := MergeOrcaScreenHistory(frame1, frame2)
	if !strings.Contains(merged, "对比维度") || !strings.Contains(merged, "4. 标签来源区分（设计快照 vs AI）") || !strings.Contains(merged, "三、结论与落地建议") {
		t.Fatalf("MergeOrcaScreenHistory lost header or tail after column-width widening:\n%s", merged)
	}
	if strings.Contains(merged, "[tagBackfillColumns.tsx](file:///D:") {
		t.Fatalf("MergeOrcaScreenHistory leaked half-streamed Row 3 fragment:\n%s", merged)
	}
	for _, rowKey := range []string{"1. 覆盖的帖子范围（最大差异）", "2. 页面入口与融合方式", "3. 「作品预览」仍有两处盲区"} {
		if cnt := strings.Count(merged, rowKey); cnt != 1 {
			t.Fatalf("expected exactly 1 occurrence of %q, got %d:\n%s", rowKey, cnt, merged)
		}
	}
}

func TestCleanOrcaHistoryStreamLinesCollapsesStreamingTableRedraws(t *testing.T) {
	footer1 := "\ue0b6 🤖 Gemini 4 Neon (High) \ue0b4"
	footer2 := "\ue0b6 ⏳ ••••••●••••• 87.1% 剩余 │ 🔄 重置: 2h 14m \ue0b4"
	// Reproduces raw `orca terminal read --cursor` output during streaming of a wide Markdown table:
	// clipped initial tail + multiple full-screen TUI redraws separated by Powerline footer rows.
	raw := []string{
		"   3. 「作品预览」仍有两处盲区   │ ① 列表缩略图写了                                     │",
		"                                 │ preview={false}（[tagBackfillColumns.tsx](file:///D: │",
		footer1,
		footer2,
		"  核心结论",
		"",
		"  不是完全同一回事，但核心能力重合了约 70%–80%。",
		"  一、哪些已经对齐（测试环境已具备的能力）",
		"   对比维度                      │ 测试环境 │ 产品需求",
		"   3. 「作品预览」仍有两处盲区   │ ① 列表缩略图写了                                     │",
		"                                 │ /赢他科技/_worktrees/appmng-wtfp-                    │",
		footer1,
		footer2,
		"  核心结论",
		"",
		"  不是完全同一回事，但核心能力重合了约 70%–80%。",
		"  一、哪些已经对齐（测试环境已具备的能力）",
		"   对比维度                      │ 测试环境 │ 产品需求",
		"   3. 「作品预览」仍有两处盲区   │ ① 列表缩略图写了                                     │",
		"                                 │ /赢他科技/_worktrees/appmng-wtfp-1380/appmng-        │",
		footer1,
		footer2,
		"  核心结论",
		"",
		"  不是完全同一回事，但核心能力重合了约 70%–80%。",
		"  一、哪些已经对齐（测试环境已具备的能力）",
		"   对比维度                          │ 测试环境 │ 产品需求",
		"   3. 「作品预览」仍有两处盲区       │ ① 列表缩略图写了 preview={false}                     │ 需要能直接看到作品画面",
		"   4. 标签来源区分（设计快照 vs AI） │ 列表页不展示标签                                     │ 区分设计快照与 AI 标签",
		"  三、结论与落地建议",
	}

	cleaned := cleanOrcaHistoryStreamLines(raw)
	joined := strings.Join(cleaned, "\n")
	if cnt := strings.Count(joined, "核心结论"); cnt != 1 {
		t.Fatalf("expected exactly 1 '核心结论', got %d:\n%s", cnt, joined)
	}
	if strings.Contains(joined, "/赢他科技/_worktrees/appmng-wtfp-") || strings.Contains(joined, "[tagBackfillColumns.tsx](file:///D:") {
		t.Fatalf("partial streaming table redraw fragments leaked into cleaned history:\n%s", joined)
	}
	if !strings.Contains(joined, "4. 标签来源区分（设计快照 vs AI）") || !strings.Contains(joined, "三、结论与落地建议") {
		t.Fatalf("final complete table rows or conclusion lost:\n%s", joined)
	}
}

func TestOrcaScreenShowsActiveWorkDetectsAcceptedPrompt(t *testing.T) {
	idleBoot := []string{
		"Antigravity CLI 1.5.22",
		"Gemini 4 Neon (High)",
		"────────────────────────────────",
		">",
		"────────────────────────────────",
		"? for shortcuts   auto · Gemini 4 Neon · high",
	}
	if orcaScreenShowsActiveWork(idleBoot) {
		t.Fatalf("idle boot screen should NOT be classified as active work")
	}

	activeWork := []string{
		"○ Thought for 10.3s (Reviewing defect tracking identifiers...)",
		"● Explored 7 files (SKILL.md, dev-workflow.md)",
		"● Spawned 1 subagent (ctrl+o to expand)",
		"● Agent(research: Screenshot Analyst) · Gemini 4 Neon Reading file · 21s",
		"auto · Gemini 4 Neon · high · 1 subagent(s)",
	}
	if !orcaScreenShowsActiveWork(activeWork) {
		t.Fatalf("active agent execution screen MUST be classified as accepted work")
	}
}

func TestOrcaScreenShowsInterruptedIdle(t *testing.T) {
	// Exact Antigravity CLI screen after Esc cancels an active turn
	agyInterrupted := []string{
		"○ Thought for 14.2s (Explicit user authorization received for production deployment verification of community...)",
		"● Ran ([Console]::OutputEncoding = [Text.Encoding]::UTF8; git fetch origin)",
		"● Called 2 MCP tools (magpie/yunxiao__list_change_requests, magpie/yunxiao__get_latest_pipeline_run) (ctrl+o to expand)",
		"  └ Interrupted · What should Antigravity CLI do instead?",
		"────────────────────────────────────────────────────────",
		">",
		"────────────────────────────────────────────────────────",
		"? for shortcuts                                         Gemini 4 Neon · high",
	}
	if !orcaScreenShowsInterruptedIdle(agyInterrupted) {
		t.Fatalf("expected Antigravity interrupted idle screen to return true")
	}

	// Claude Code interrupt screen
	claudeInterrupted := []string{
		"● Bash(git status)",
		"  ⎿ Interrupted · What should Claude do instead?",
		"────────────────────────────────────────────────────────",
		"❯",
		"────────────────────────────────────────────────────────",
		"? for shortcuts",
	}
	if !orcaScreenShowsInterruptedIdle(claudeInterrupted) {
		t.Fatalf("expected Claude interrupted idle screen to return true")
	}

	// Codex interrupt screen with trailing /feedback hint
	codexInterrupted := []string{
		"■ Conversation interrupted - tell the model what to do differently.",
		"Something went wrong? Hit /feedback to report the issue.",
		"›",
	}
	if !orcaScreenShowsInterruptedIdle(codexInterrupted) {
		t.Fatalf("expected Codex interrupted idle screen to return true")
	}

	// Active execution AFTER an earlier interrupt MUST return false
	stillRunning := []string{
		"  └ Interrupted · What should Antigravity CLI do instead?",
		"> 继续排查",
		"⣿ Running command...",
		"esc to cancel · Gemini 4 Neon · high",
	}
	if orcaScreenShowsInterruptedIdle(stillRunning) {
		t.Fatalf("expected screen with active execution to return false")
	}

	// Completed normal turn AFTER a historical interrupt MUST return false
	historicalInterruptThenReply := []string{
		"  └ Interrupted · What should Antigravity CLI do instead?",
		"> 换个方案检查一下",
		"已完成检查，接口返回正常。",
		"────────────────────────────────────────────────────────",
		">",
		"────────────────────────────────────────────────────────",
		"? for shortcuts                                         Gemini 4 Neon · high",
	}
	if orcaScreenShowsInterruptedIdle(historicalInterruptThenReply) {
		t.Fatalf("expected historical interrupt followed by a newer reply to return false")
	}
}

func TestExtractOrcaLaunchInfoWithBOMAndAliveCache(t *testing.T) {
	// Reproduces Run 1 JSON payload with UTF-8 BOM prefix
	raw := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`{
  "id": "65740a9d-b9d5-4107-9424-716fd173454e",
  "ok": true,
  "result": {
    "outcome": {
      "kind": "terminal",
      "handle": "term_255a9b95-a00b-4eec-baba-1f8af07ab514",
      "paneKey": "a27f5d7f-6d64-4dfd-9111-222233334444:leaf1"
    }
  }
}`)...)
	info := extractOrcaLaunchInfo(raw)
	if info.TerminalHandle != "term_255a9b95-a00b-4eec-baba-1f8af07ab514" {
		t.Fatalf("expected TerminalHandle from BOM JSON, got %+v", info)
	}
	if info.PaneKey != "a27f5d7f-6d64-4dfd-9111-222233334444:leaf1" {
		t.Fatalf("expected PaneKey from BOM JSON, got %+v", info)
	}

	fakeExe := `C:\fake\orca-alive-test.exe`
	if isOrcaRecentlyAlive(fakeExe, 30*time.Second) {
		t.Fatalf("unexpected alive cache hit before markOrcaAlive")
	}
	markOrcaAlive(fakeExe)
	if !isOrcaRecentlyAlive(fakeExe, 30*time.Second) {
		t.Fatalf("expected alive cache hit right after markOrcaAlive")
	}
}

func TestPickBestOrcaSearchResumeCmdRejectsUnrelatedSnippetMention(t *testing.T) {
	// Reproduces exact dt_482a8d3b hijack: an unrelated StarHelm debugging conversation in D:\mywork
	// casually mentions "dt_482a8d3b" and "填写 OONA 项目周报" in its snippet!
	var unrelated orcaSearchHit
	unrelated.Agent = "antigravity"
	unrelated.SessionID = "36b90288-c788-4170-9a38-93a655a2dd9f"
	unrelated.Title = "星舵派发时选择 orca 智能体与模型"
	unrelated.Cwd = `D:\mywork`
	unrelated.ResumeCommand = `agy --conversation "36b90288-c788-4170-9a38-93a655a2dd9f"`
	unrelated.Evidence.Snippet = `这条任务（dt_482a8d3b「填写 OONA 项目周报」）一共派发了两次，因为共用 45 秒超时导致失败`

	got := pickBestOrcaSearchResumeCmd([]orcaSearchHit{unrelated}, "dt_482a8d3b", "填写 OONA 项目周报", `D:\赢他科技`, nil)
	if got != "" {
		t.Fatalf("expected unrelated debug conversation mentioning taskID in snippet to be REJECTED, got %q", got)
	}

	// Meanwhile, a genuine task conversation referencing `tasks/dt_482a8d3b` MUST still match cleanly!
	var owned orcaSearchHit
	owned.Agent = "antigravity"
	owned.SessionID = "11111111-2222-3333-4444-555555555555"
	owned.Title = "任务：《填写 OONA 项目周报》"
	owned.Cwd = `D:\赢他科技`
	owned.ResumeCommand = `agy --conversation "11111111-2222-3333-4444-555555555555"`
	owned.Evidence.Snippet = `请阅读并执行：C:\Users\27083\AppData\Local\StarHelm\Data\tasks\dt_482a8d3b\attachments\starhelm-prompt.md`

	got2 := pickBestOrcaSearchResumeCmd([]orcaSearchHit{unrelated, owned}, "dt_482a8d3b", "填写 OONA 项目周报", `D:\赢他科技`, nil)
	if !strings.Contains(got2, "11111111-2222-3333-4444-555555555555") {
		t.Fatalf("expected genuine task conversation to be selected, got %q", got2)
	}

	// combineOrcaTranscriptWithLiveFrame MUST NEVER glue an unrelated transcript above a fresh boot banner!
	unrelatedHist := "已做的修复（runners.go）：\n1. 准备阶段与启动阶段彻底拆开独立计时\n2. 给 Orca 存活状态加上缓存"
	freshLive := strings.Join([]string{
		"   ▄▀▀▄        Antigravity CLI 1.5.22",
		"  ▀▀▀▀▀▀       fzx1623447144@gmail.com (Google AI Ultra)",
		" ▀▀▀▀▀▀▀▀      Gemini 4 Neon (High)",
		"▄▀▀    ▀▀▄     D:/赢他科技",
		"> 任务：《填写 OONA 项目周报》。请阅读并执行：C:\\Users\\27083\\AppData\\Local\\StarHelm\\Data\\tasks\\dt_482a8d3b\\attachments\\starhelm-prompt.md",
		"○ Thought for 17.8s",
	}, "\n")
	combined := combineOrcaTranscriptWithLiveFrame(unrelatedHist, freshLive)
	if strings.Contains(combined, "准备阶段与启动阶段彻底拆开独立计时") {
		t.Fatalf("combineOrcaTranscriptWithLiveFrame glued unrelated transcript above fresh boot banner:\n%s", combined)
	}
	if !strings.Contains(combined, "Antigravity CLI 1.5.22") || !strings.Contains(combined, "填写 OONA 项目周报") {
		t.Fatalf("combineOrcaTranscriptWithLiveFrame lost live boot screen:\n%s", combined)
	}
}

func TestMergeOrcaScreenHistoryActionCollapseAndLongThoughtWrapNeverFreeze(t *testing.T) {
	rule := strings.Repeat("─", 80)
	// Build a realistic Antigravity live screen with 18 expanded tool calls + a 6-line wrapped live steps checklist.
	var frame1Lines []string
	frame1Lines = append(frame1Lines,
		"> 执行线上生产发布，按步骤推进",
		"● Explored 6 files (SKILL.md, envdock__config_list.json, +4)",
	)
	for i := 1; i <= 18; i++ {
		frame1Lines = append(frame1Lines, fmt.Sprintf("● Called MCP tool #%02d (magpie/dbx__dbx_execute_batch step=%d)", i, i))
	}
	frame1Lines = append(frame1Lines,
		"⣟  1/7 steps · Database execution failure stems from explicit transaction statements",
		"   injected into the SQL payload, which the protocol layer rejects. Removing these",
		"   transactional wrappers allows sequential idempotent execution to proceed normally.",
		"   Meanwhile, external production flags confirm that legacy data synchronization",
		"   interface remains idle standby with zero lag across all production clusters.",
		"   Proceeding with standard stabilization protocol per deployment guide... 31s",
		"  ⎿  ✓ 阶段 0：群通知与生产通道就绪",
		"     ● 阶段 1：OpenSearch、DB 脚本与路由报备",
		"     ○ 阶段 2：生产 Apollo 配置预发布与校验",
		rule, ">", rule, "esc to cancel  auto · Gemini 4 Neon · high",
	)
	frame1 := strings.Join(frame1Lines, "\n")

	// Frame 2: Antigravity collapses the 18 actions into a single `… 18 more actions …` line
	// AND appends fresh new live steps below! (Previously prefixEnd+len(newMain)+12 < len(prevMain) froze!)
	frame2 := strings.Join([]string{
		"● Explored 6 files (SKILL.md, envdock__config_list.json, +4)",
		"… 18 more actions (4 reads, 2 edits, 1 command, 11 tools) …",
		"● Ran (ego-browser nodejs -e \"ego_04_kuboard_and_sync.mjs\")",
		"● Calling 1 MCP tool (magpie/dbx__dbx_close_session) (ctrl+o to expand)",
		"⢸  2/7 steps · Running command... 5s",
		"  ⎿  ✓ 阶段 0：群通知与生产通道就绪",
		"     ✓ 阶段 1：OpenSearch、DB 脚本与路由报备",
		"     ● 阶段 2：生产 Apollo 配置预发布与校验",
		rule, ">", rule, "esc to cancel  auto · Gemini 4 Neon · high",
	}, "\n")

	merged := MergeOrcaScreenHistory(frame1, frame2)
	if !strings.Contains(merged, "… 18 more actions") || !strings.Contains(merged, "ego_04_kuboard_and_sync.mjs") {
		t.Fatalf("MergeOrcaScreenHistory froze and dropped live output after TUI action collapse:\n%s", merged)
	}
	if !strings.Contains(merged, "⢸  2/7 steps · Running command... 5s") || !strings.Contains(merged, "● 阶段 2：生产 Apollo 配置预发布与校验") {
		t.Fatalf("MergeOrcaScreenHistory froze on old 1/7 steps checklist instead of updating to 2/7 steps:\n%s", merged)
	}
	if strings.Contains(merged, "31s") {
		t.Fatalf("MergeOrcaScreenHistory leaked stale 6-line wrapped 1/7 steps thought into main history:\n%s", merged)
	}

	// Frame 3: subsequent live timer tick (5s -> 12s) + new completed tool call must also advance cleanly!
	frame3 := strings.Join([]string{
		"● Explored 6 files (SKILL.md, envdock__config_list.json, +4)",
		"… 18 more actions (4 reads, 2 edits, 1 command, 11 tools) …",
		"● Ran (ego-browser nodejs -e \"ego_04_kuboard_and_sync.mjs\")",
		"● Called 1 MCP tool (magpie/dbx__dbx_close_session)",
		"● Edited 1 file (apollo_prod_release.py) (ctrl+o to expand)",
		"⣯  2/7 steps · Editing files... 12s",
		"  ⎿  ✓ 阶段 0：群通知与生产通道就绪",
		"     ✓ 阶段 1：OpenSearch、DB 脚本与路由报备",
		"     ● 阶段 2：生产 Apollo 配置预发布与校验",
		rule, ">", rule, "esc to cancel  auto · Gemini 4 Neon · high",
	}, "\n")
	merged2 := MergeOrcaScreenHistory(merged, frame3)
	if !strings.Contains(merged2, "apollo_prod_release.py") || !strings.Contains(merged2, "Editing files... 12s") {
		t.Fatalf("MergeOrcaScreenHistory failed to advance on Frame 3:\n%s", merged2)
	}
}

func TestMergeOrcaScreenHistoryDeduplicatesSubagentFooterPanel(t *testing.T) {
	rule := strings.Repeat("─", 140)
	wideHint := "? for shortcuts" + strings.Repeat(" ", 120) + "auto · Gemini 4 Neon · high · 2 subagent(s)"
	pill1 := "\ue0b6 🤖 Gemini 4 Neon (High) \ue0b4"
	pill2 := "\ue0b6 ⏳ •••••••●•••• 92.3% 剩余 │ 🔄 重置: 1h 46m \ue0b4"

	frame1 := strings.Join([]string{
		"> 你确认下改动是否会有影响。",
		"● Spawned 2 subagents",
		"  正在并行审查 6 个代码仓的源码定时任务、数据库读写和序列化时区逻辑。",
		rule,
		">",
		rule,
		"  ● Agent(research: push_center and appmng TZ Auditor) · Gemini 4 Neon  Configuration properties reveal explicit Jackson date serialization formats targeting the Shanghai time zone... · 2m40s",
		"  ● Agent(research: bffoona and community TZ Auditor) · Gemini 4 Neon  Unexpectedly, the community module contains zero non-UTC SQL functions in runtime code, diverging from initia... · 2m42s",
		rule,
		wideHint,
		pill1,
		pill2,
	}, "\n")

	frame2 := strings.Join([]string{
		"> 你确认下改动是否会有影响。",
		"● Spawned 2 subagents",
		"  正在并行审查 6 个代码仓的源码定时任务、数据库读写和序列化时区逻辑。",
		rule,
		">",
		rule,
		"  ● Agent(research: push_center and appmng TZ Auditor) · Gemini 4 Neon  External property sources define explicit timezone parameters, yet the application codebase mixes local time... · 2m44s",
		"  ● Agent(research: bffoona and community TZ Auditor) · Gemini 4 Neon  Running command · 2m46s",
		rule,
		wideHint,
		pill1,
		pill2,
	}, "\n")

	merged := MergeOrcaScreenHistory(frame1, frame2)
	if cnt := strings.Count(merged, "Agent(research: push_center"); cnt != 1 {
		t.Fatalf("expected subagent footer to appear once (latest only), got %d:\n%s", cnt, merged)
	}
	if cnt := strings.Count(merged, "\n>\n"); cnt != 1 {
		t.Fatalf("expected empty prompt box '>' to appear once (footer only), got %d:\n%s", cnt, merged)
	}
	if strings.Contains(merged, "2m40s") || !strings.Contains(merged, "2m46s") {
		t.Fatalf("expected latest subagent frame (2m46s) without stale 2m40s, got:\n%s", merged)
	}

	// Self-heal already-polluted multi-stack history (like pre-fix task_screens) via CleanOrcaStartupPreamble & MergeOrcaScreenHistory!
	polluted := strings.Join([]string{
		"> 你确认下改动是否会有影响。",
		"● Spawned 2 subagents",
		"  正在并行审查 6 个代码仓的源码定时任务、数据库读写和序列化时区逻辑。",
		rule, ">", rule,
		"  ● Agent(research: push_center and appmng TZ Auditor) · Gemini 4 Neon  Old snapshot A... · 2m40s",
		"  ● Agent(research: bffoona and community TZ Auditor) · Gemini 4 Neon  Old snapshot B... · 2m42s",
		rule, ">", rule,
		"  ● Agent(research: push_center and appmng TZ Auditor) · Gemini 4 Neon  Old snapshot C... · 2m44s",
		"  ● Agent(research: bffoona and community TZ Auditor) · Gemini 4 Neon  Old snapshot D... · 2m46s",
		rule, ">", rule,
		"  ● Agent(research: push_center and appmng TZ Auditor) · Gemini 4 Neon  Latest live... · 5m59s",
		"  ● Agent(research: bffoona and community TZ Auditor) · Gemini 4 Neon  Running command · 6m1s",
		rule,
		wideHint,
		pill1,
	}, "\n")
	healed := CleanOrcaStartupPreamble(polluted)
	if strings.Contains(healed, "Old snapshot A") || strings.Contains(healed, "Old snapshot C") {
		t.Fatalf("CleanOrcaStartupPreamble failed to remove leaked stacked subagent footers:\n%s", healed)
	}
	if !strings.Contains(healed, "5m59s") || !strings.Contains(healed, "正在并行审查 6 个代码仓") {
		t.Fatalf("CleanOrcaStartupPreamble lost main body or latest subagent footer:\n%s", healed)
	}
}

func TestSplitOrcaScreenFooterStripsWrappedHintAndPromptBox(t *testing.T) {
	rule := strings.Repeat("─", 80)
	frame1 := strings.Join([]string{
		"> 本周周报总结",
		"● Edited 1 file (collect.py)",
		"⣿ Running command... 1s",
		rule,
		">",
		rule,
		"esc to cancel                                          auto · Gemini 4",
		"Neon · high",
		"\ue0b6 🤖 Gemini 4 Neon (High) \ue0b4",
	}, "\n")

	main1, footer1 := splitOrcaScreenFooter(strings.Split(frame1, "\n"))
	joinedMain := strings.Join(main1, "\n")
	if strings.Contains(joinedMain, "esc to cancel") || strings.Contains(joinedMain, "Neon · high") || strings.Contains(joinedMain, "\n>\n") || strings.HasSuffix(strings.TrimSpace(joinedMain), ">") {
		t.Fatalf("expected wrapped hint and prompt box stripped into footer, got main:\n%s", joinedMain)
	}
	if !strings.Contains(joinedMain, "● Edited 1 file (collect.py)") {
		t.Fatalf("expected main body preserved, got main:\n%s", joinedMain)
	}
	joinedFooter := strings.Join(footer1, "\n")
	if !strings.Contains(joinedFooter, "esc to cancel") || !strings.Contains(joinedFooter, "Neon · high") {
		t.Fatalf("expected wrapped hint retained in footer, got:\n%s", joinedFooter)
	}

	frame2 := strings.Join([]string{
		"> 本周周报总结",
		"● Edited 1 file (collect.py)",
		"● Ran (python -X utf8 collect.py)",
		rule,
		">",
		rule,
		"esc to cancel                                          auto · Gemini 4",
		"Neon · high",
		"\ue0b6 🤖 Gemini 4 Neon (High) \ue0b4",
	}, "\n")
	merged := MergeOrcaScreenHistory(frame1, frame2)
	if cnt := strings.Count(merged, "esc to cancel"); cnt != 1 {
		t.Fatalf("expected at most 1 footer copy after merging wrapped hint frames, got %d:\n%s", cnt, merged)
	}
	if cnt := strings.Count(merged, "Neon · high"); cnt != 1 {
		t.Fatalf("expected at most 1 wrapped continuation copy, got %d:\n%s", cnt, merged)
	}
}

func TestCollapseOrcaSpinnerAndRunningCommandDuplicates(t *testing.T) {
	polluted := strings.Join([]string{
		"> C:\\Users\\27083\\AppData\\Local\\StarHelm\\Data\\tasks\\batch_0ffc0c94\\attachments\\att_dc74f11d_screenshot-234250.png",
		"  标签核验的分页组件显示和滚动条不对，你参考下其他页面的处理。",
		"⠇ Initial assumption targeted a standard layout adjustment, revealing divergent component styling....",
		"⠸ Initial assumption targeted a standard layout adjustment, revealing divergent component styling.... 1s",
		"⠼ Initial assumption targeted a standard layout adjustment, revealing divergent component styling.... 2s",
		"⠴ Initial assumption targeted a standard layout adjustment, revealing divergent component styling.... 3s",
		"⠦ Initial assumption targeted a standard layout adjustment, revealing divergent component styling.... 5s",
		"⠧ Initial assumption targeted a standard layout adjustment, revealing divergent component styling.... 6s",
		"⠇ Initial assumption targeted a standard layout adjustment, revealing divergent component styling.... 7s",
		"○ Thought for 18.3s (Initial assumption targeted a standard layout adjustment, revealing divergent component styling.)",
		"● Spawned 1 subagent",
		"● Explored 1 file (javascript.md)",
		"● Running (python -X utf8 -c \"import subprocess ...\") (ctrl+o to expand)",
		"⠋ Running command...",
		"⠙ Running command... 1s",
		"● Ran (python -X utf8 -c \"import subprocess ...\") (ctrl+o to expand)",
		"⠋ Running command... 1s",
		"● Running (python -X utf8 -c \"import subprocess ... e=200\") (ctrl+o to expand)",
		"○ Running (python -X utf8 -c \"import subprocess ... e=120\") (ctrl+o to expand)",
		"⠙ Running command... 2s",
		"● Ran 2 commands (python -X utf8 -c \"... ×2\") (ctrl+o to expand)",
	}, "\n")

	healed := CleanOrcaStartupPreamble(polluted)
	if strings.Contains(healed, "Initial assumption targeted a standard layout adjustment, revealing divergent component styling....") {
		t.Fatalf("expected ticking Braille thought previews to be removed once Thought for 18.3s arrived:\n%s", healed)
	}
	if strings.Contains(healed, "Running command...") {
		t.Fatalf("expected buried Running command... spinners removed:\n%s", healed)
	}
	if strings.Contains(healed, "Running (python") {
		t.Fatalf("expected in-progress Running (...) lines superseded by Ran lines:\n%s", healed)
	}
	for _, mustKeep := range []string{
		"○ Thought for 18.3s",
		"● Spawned 1 subagent",
		"● Explored 1 file (javascript.md)",
		"● Ran (python -X utf8 -c",
		"● Ran 2 commands (python -X utf8 -c",
	} {
		if !strings.Contains(healed, mustKeep) {
			t.Fatalf("expected finalized line %q preserved, got:\n%s", mustKeep, healed)
		}
	}

	// Live active thinking (before Thought for arrives) should keep ONLY the single latest tick (7s), not 1s..6s
	stillThinking := strings.Join([]string{
		"⠇ Initial assumption targeted a standard layout adjustment.... 1s",
		"⠼ Initial assumption targeted a standard layout adjustment.... 2s",
		"⠧ Initial assumption targeted a standard layout adjustment.... 7s",
	}, "\n")
	healedLive := CleanOrcaStartupPreamble(stillThinking)
	if strings.Contains(healedLive, "1s") || strings.Contains(healedLive, "2s") || !strings.Contains(healedLive, "7s") {
		t.Fatalf("expected only latest live spinner tick (7s) kept, got:\n%s", healedLive)
	}
}

func TestMergeOrcaScreenHistoryShortPromptWithLiveSpinner(t *testing.T) {
	rule := strings.Repeat("─", 80)
	footer := []string{rule, ">", rule, "esc to cancel  auto · Gemini 4 Neon · high"}

	frame1 := strings.Join(append([]string{
		"另外，云效上 WTFP-1483 和 WTFP-1484 目前挂的是第一版验收图，告诉我一声我顺手补上。",
		"",
		"> 可以，补上。",
	}, footer...), "\n")

	frame2 := strings.Join(append([]string{
		"> 可以，补上。",
		"⠇ Images require uploading via isolated execution....",
	}, footer...), "\n")

	frame3 := strings.Join(append([]string{
		"> 可以，补上。",
		"⠸ Images require uploading via isolated execution.... 2s",
	}, footer...), "\n")

	frame4 := strings.Join(append([]string{
		"> 可以，补上。",
		"⠴ Screenshots captured from the internal dashboard require sanitization...",
		"concise documentation across target work items.... 6s",
	}, footer...), "\n")

	frame5 := strings.Join(append([]string{
		"> 可以，补上。",
		"⠦ Screenshots captured from the internal dashboard require sanitization...",
		"concise documentation across target work items.... 8s",
	}, footer...), "\n")

	acc := MergeOrcaScreenHistory(frame1, frame2)
	acc = MergeOrcaScreenHistory(acc, frame3)
	acc = MergeOrcaScreenHistory(acc, frame4)
	acc = MergeOrcaScreenHistory(acc, frame5)

	if cnt := strings.Count(acc, "> 可以，补上。"); cnt != 1 {
		t.Fatalf("expected short prompt '> 可以，补上。' to appear ONCE, got %d:\n%s", cnt, acc)
	}
	if strings.Contains(acc, "Images require") || strings.Contains(acc, "6s") {
		t.Fatalf("expected superseded thinking ticks removed, got:\n%s", acc)
	}
	if !strings.Contains(acc, "另外，云效上 WTFP-1483") || !strings.Contains(acc, "8s") {
		t.Fatalf("expected earlier assistant reply and latest 8s spinner preserved, got:\n%s", acc)
	}

	// Self-heal already-duplicated persisted SQLite screen via CleanOrcaStartupPreamble
	polluted := strings.Join([]string{
		"另外，云效上 WTFP-1483 和 WTFP-1484...",
		"",
		"> 可以，补上。",
		"",
		"> 可以，补上。",
		"⠇ Images require uploading via isolated execution....",
		"",
		"> 可以，补上。",
		"⠸ Images require uploading via isolated execution.... 2s",
		"",
		"> 可以，补上。",
		"⠦ Screenshots captured from the internal dashboard require sanitization...",
		"concise documentation across target work items.... 8s",
	}, "\n")
	healed := CleanOrcaStartupPreamble(polluted)
	if cnt := strings.Count(healed, "> 可以，补上。"); cnt != 1 {
		t.Fatalf("CleanOrcaStartupPreamble failed to collapse duplicate short prompt stacks, got %d:\n%s", cnt, healed)
	}
	if !strings.Contains(healed, "8s") || strings.Contains(healed, "2s") {
		t.Fatalf("CleanOrcaStartupPreamble should keep only latest 8s thinking state, got:\n%s", healed)
	}
}

func TestStripQuestionTUIAndCollapseChecklistMoreDuplicates(t *testing.T) {
	rule := strings.Repeat("─", 80)
	polluted := strings.Join([]string{
		"Question",
		rule,
		"Question 3/3: WTFP-1500 (推荐池口径与 400 曝光死信) 是否按上述纯服务端零客户端改动方案一并修复？",
		"> 1. (Recommended) 同意：修删帖时序+理论入池口径+快照标记",
		"  2. 只修口径和删帖时序，暂不加 Redis 映射纠偏",
		"  3. Write-in...",
		"  ↑/↓ Navigate · ← Back · enter Submit All · esc Skip",
		rule,
		"○ Thought for 27.1s (Selected plan A)",
		"● Called 3 MCP tools (magpie/dbx__dbx_execute_query ×3)",
		"● Explored 3 files (yunxiao__get_work_item_workflow.json)",
		"⣿ 1/8 steps · Calling MCP tool... 1s",
		"  ⎿  ✓ Investigate root causes and align plan",
		"     ● Verify 1.2.0 unknown cause and mark items in-progress",
		"     ○ Merge MRs and deploy to test environment",
		"     ⋮ 2 more",
		"     ⋮ 2 more",
		"     ⋮ 2 more",
		"     ⋮ 2 more",
	}, "\n")

	healed := CleanOrcaStartupPreamble(polluted)
	if strings.Contains(healed, "Question 3/3:") || strings.Contains(healed, "Write-in...") || strings.Contains(healed, "↑/↓ Navigate") {
		t.Fatalf("expected interactive Question TUI widget stripped from terminal history:\n%s", healed)
	}
	if cnt := strings.Count(healed, "⋮ 2 more"); cnt != 1 {
		t.Fatalf("expected '⋮ 2 more' collapsed to 1, got %d:\n%s", cnt, healed)
	}
	if !strings.Contains(healed, "○ Thought for 27.1s") || !strings.Contains(healed, "● Called 3 MCP tools") || !strings.Contains(healed, "1/8 steps") {
		t.Fatalf("expected real execution output and checklist preserved:\n%s", healed)
	}

	// Verify live checklist with `⋮ 2 more` merges cleanly without stacking `⋮ 2 more` across ticks!
	footer := []string{rule, ">", rule, "esc to cancel  auto · Gemini 4 Neon · high"}
	f1 := strings.Join(append([]string{
		"● Explored 3 files (a.go)",
		"⣿ 1/8 steps · Calling MCP tool... 1s",
		"  ⎿  ✓ Investigate root causes",
		"     ● Verify 1.2.0",
		"     ⋮ 2 more",
	}, footer...), "\n")
	f2 := strings.Join(append([]string{
		"● Explored 3 files (a.go)",
		"⣿ 1/8 steps · Calling MCP tool... 5s",
		"  ⎿  ✓ Investigate root causes",
		"     ● Verify 1.2.0",
		"     ⋮ 2 more",
	}, footer...), "\n")
	merged := MergeOrcaScreenHistory(f1, f2)
	if cnt := strings.Count(merged, "⋮ 2 more"); cnt != 1 {
		t.Fatalf("expected merged checklist with '⋮ 2 more' to have count=1, got %d:\n%s", cnt, merged)
	}

	// Verify a LIVE trailing Question block at the bottom of the screen (only CLI footer chrome below)
	// is PRESERVED by Go so the frontend can hide it when activeCheckpoint intercepts it and still show
	// it when external modal did NOT intercept it!
	liveQ := strings.Join(append([]string{
		"已完成 4 项排查，请拍板：",
		"Question",
		rule,
		"Question 2/3: WTFP-1468 (搜索支持搜索用户 ID): 希望按哪种匹配与生效范围实现?",
		"> 1. (Recommended) 方案 A: 仅改 community 搜用户+联想",
		"  2. 方案 B: 升级 ES 索引 mapping",
		"  3. Write-in...",
		"  ↑/↓ Navigate · ← Back · → Next · enter Select · esc Skip",
	}, footer...), "\n")
	cleanedLiveQ := CleanOrcaStartupPreamble(liveQ)
	if !strings.Contains(cleanedLiveQ, "Question 2/3:") || !strings.Contains(cleanedLiveQ, "方案 A") {
		t.Fatalf("expected live trailing Question block preserved for frontend intercept check, got:\n%s", cleanedLiveQ)
	}
}
