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
			Evidence:      struct{ Snippet string `json:"snippet"` }{Snippet: `提到 oona-设计卡款式归类失效了`},
		},
		{
			Agent:         "claude",
			SessionID:     "random-mention-uuid",
			Title:         "周报汇总与项目排期",
			Cwd:           `D:\other`,
			ResumeCommand: `claude --resume "random-mention-uuid"`,
			Evidence:      struct{ Snippet string `json:"snippet"` }{Snippet: `本周跟踪了 oona-设计卡款式归类失效了 进展`},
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
