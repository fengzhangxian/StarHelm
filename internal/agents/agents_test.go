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
	if !slices.Contains(args, "--resume") || !slices.Contains(args, "plan") || !slices.Contains(args, "--model") {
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
	// Freedom-first: autonomous_local with default hard_deny passes ZERO --disallowedTools or --settings!
	argsAutoDefault := buildClaudeArgs(RunSpec{
		PermissionMode:  domain.PermAutonomousLocal,
		IsolationPolicy: domain.IsolationHardDeny,
	}, "")
	if slices.Contains(argsAutoDefault, "--disallowedTools") || slices.Contains(argsAutoDefault, "--add-dir") {
		t.Fatalf("claude autonomous_local default must keep minimal args without --disallowedTools/--add-dir: %v", argsAutoDefault)
	}

	// 3. Agy official stream-json headless protocol + minimal autonomous defaults
	agySettingsGuard, err := EnsureAgySettingsConfig(t.TempDir(), domain.IsolationFull, domain.PermEditable)
	if err != nil {
		t.Fatalf("EnsureAgySettingsConfig(editable): %v", err)
	}
	agySettingsRaw, _ := os.ReadFile(agySettingsGuard)
	if !strings.Contains(string(agySettingsRaw), `"mcp(*)"`) || !strings.Contains(string(agySettingsRaw), `"command(git push)"`) {
		t.Fatalf("unexpected agy guarded settings content: %s", string(agySettingsRaw))
	}
	agySettingsAuto, err := EnsureAgySettingsConfig(t.TempDir(), domain.IsolationHardDeny, domain.PermAutonomousLocal)
	if err != nil {
		t.Fatalf("EnsureAgySettingsConfig(auto): %v", err)
	}
	if agySettingsAuto != "" {
		t.Fatalf("expected empty agy settings path for autonomous_local default, got %q", agySettingsAuto)
	}
	agyArgs := buildAgyArgs(RunSpec{
		AttachDir:         `D:\attach`,
		PermissionMode:    domain.PermReadOnly,
		Model:             "gemini-4-neon-high",
		Effort:            "xhigh",
		AgySettingsConfig: agySettingsGuard,
	}, "conv-9")
	for _, want := range []string{"--input-format", "stream-json", "--output-format", "--conversation", "conv-9", "--model", "gemini-4-neon-high", "--effort", "xhigh", "--sandbox", "plan", "--settings", agySettingsGuard} {
		if !slices.Contains(agyArgs, want) {
			t.Fatalf("missing official agy flag %q in %v", want, agyArgs)
		}
	}
	if slices.Contains(agyArgs, "--disable-slash-commands") || slices.Contains(agyArgs, "--dangerously-skip-permissions") || slices.Contains(agyArgs, "--print") {
		t.Fatalf("agy readonly args must NOT pass --disable-slash-commands, --dangerously-skip-permissions, or bare --print: %v", agyArgs)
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
	// 4. Claude PermEditable must NOT pass invalid --permission-mode default or --dangerously-skip-permissions
	claudeEditArgs := buildClaudeArgs(RunSpec{PermissionMode: domain.PermEditable, IsolationPolicy: domain.IsolationHardDeny}, "")
	if slices.Contains(claudeEditArgs, "default") || slices.Contains(claudeEditArgs, "bypassPermissions") || slices.Contains(claudeEditArgs, "--dangerously-skip-permissions") {
		t.Fatalf("claude editable args passed invalid/unexpected permission mode: %v", claudeEditArgs)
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
	// Freedom-first minimal prompt MUST NOT inject heavy restrictive walls that conflict with agent rules!
	for _, forbidden := range []string{"执行权限与安全边界", "来源写权限硬隔离", "禁止把附件复制到代码仓库", "external_task_data"} {
		if strings.Contains(prompt, forbidden) {
			t.Fatalf("expected minimal freedom-first prompt NOT to contain %q, got:\n%s", forbidden, prompt)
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

	// Internal triage prompt filter
	if !isStarHelmInternalSearchTitle("你是星舵（StarHelm）的钉钉待办智能判定与闭环引擎") {
		t.Fatalf("expected StarHelm triage prompt to be filtered out")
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
