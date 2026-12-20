package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/pty"
)

func TestShouldUseNativePTYRouting(t *testing.T) {
	for _, st := range []domain.StationID{
		domain.StationClaude,
		domain.StationCodex,
		domain.StationAgy,
		domain.StationCursor,
		domain.StationDeepSeekHarness,
	} {
		if !ShouldUseNativePTY(st, "") {
			t.Fatalf("expected %s with empty launchMode to default to PTY", st)
		}
		if !ShouldUseNativePTY(st, "pty") {
			t.Fatalf("expected %s with launchMode=pty to use PTY", st)
		}
		if ShouldUseNativePTY(st, "stream") {
			t.Fatalf("expected %s with launchMode=stream to opt out of PTY", st)
		}
	}
	if !ShouldUseNativePTY(domain.StationCodex, "desktop") || !ShouldUseNativePTY(domain.StationCodex, "cli") {
		t.Fatalf("expected codex legacy desktop/cli modes to use native PTY")
	}
	if ShouldUseNativePTY(domain.StationCursor, "headless") || ShouldUseNativePTY(domain.StationCursor, "acp") {
		t.Fatalf("expected cursor headless/acp modes to opt out of PTY")
	}
	if ShouldUseNativePTY(domain.StationDeepSeekHarness, "acp") || ShouldUseNativePTY(domain.StationDeepSeekHarness, "headless") {
		t.Fatalf("expected deepseek_harness acp/headless modes to opt out of PTY")
	}
	for _, nonPTY := range []domain.StationID{domain.StationOrca, domain.StationT3Code, domain.StationID("custom:demo")} {
		if ShouldUseNativePTY(nonPTY, "") || ShouldUseNativePTY(nonPTY, "pty") {
			t.Fatalf("expected non-CLI station %s to never use StarHelm native PTY", nonPTY)
		}
	}
}

func TestBuildPTYLaunchOptionsAll5Stations(t *testing.T) {
	// 1. Claude new session pre-assigns --session-id UUID; resume uses --resume
	opts, preSID, err := BuildPTYLaunchOptions(RunSpec{
		StationID:      domain.StationClaude,
		ExecutablePath: "claude.exe",
		WorkDir:        `D:\repo`,
		Model:          "sonnet",
		Effort:         "high",
		PermissionMode: domain.PermAutonomousLocal,
	}, "", 120, 36)
	if err != nil || preSID == "" {
		t.Fatalf("claude new PTY opts failed: preSID=%q err=%v", preSID, err)
	}
	if !slices.Contains(opts.Args, "--session-id") || !slices.Contains(opts.Args, preSID) || !slices.Contains(opts.Args, "--dangerously-skip-permissions") {
		t.Fatalf("unexpected claude new args: %v", opts.Args)
	}
	optsRes, preSIDRes, err := BuildPTYLaunchOptions(RunSpec{
		StationID:      domain.StationClaude,
		ExecutablePath: "claude.exe",
		PermissionMode: domain.PermReadOnly,
	}, "sid-abc", 120, 36)
	if err != nil || preSIDRes != "sid-abc" || !slices.Contains(optsRes.Args, "--resume") || !slices.Contains(optsRes.Args, "plan") || !slices.Contains(optsRes.Args, "--disallowedTools") {
		t.Fatalf("unexpected claude resume args (must enforce --disallowedTools in readonly): %v (sid=%q err=%v)", optsRes.Args, preSIDRes, err)
	}

	// 2. Codex new vs resume
	optsCodex, _, err := BuildPTYLaunchOptions(RunSpec{
		StationID:      domain.StationCodex,
		ExecutablePath: "codex.exe",
		WorkDir:        `D:\repo`,
		PermissionMode: domain.PermAutonomousLocal,
		Sandbox:        "off",
	}, "codex-123", 120, 36)
	if err != nil || len(optsCodex.Args) < 2 || optsCodex.Args[0] != "resume" || optsCodex.Args[1] != "codex-123" || !slices.Contains(optsCodex.Args, "danger-full-access") {
		t.Fatalf("unexpected codex resume args: %v err=%v", optsCodex.Args, err)
	}

	// 3. Agy resume + editable both include --dangerously-skip-permissions
	optsAgy, _, err := BuildPTYLaunchOptions(RunSpec{
		StationID:      domain.StationAgy,
		ExecutablePath: "agy.exe",
		PermissionMode: domain.PermAutonomousLocal,
	}, "conv-999", 120, 36)
	if err != nil || !slices.Contains(optsAgy.Args, "--conversation") || !slices.Contains(optsAgy.Args, "conv-999") || !slices.Contains(optsAgy.Args, "--dangerously-skip-permissions") {
		t.Fatalf("unexpected agy args: %v err=%v", optsAgy.Args, err)
	}
	optsAgyEdit, _, err := BuildPTYLaunchOptions(RunSpec{
		StationID:      domain.StationAgy,
		ExecutablePath: "agy.exe",
		PermissionMode: domain.PermEditable,
	}, "", 120, 36)
	if err != nil || !slices.Contains(optsAgyEdit.Args, "--dangerously-skip-permissions") {
		t.Fatalf("expected agy editable PTY args to include --dangerously-skip-permissions: %v err=%v", optsAgyEdit.Args, err)
	}

	// 4. Cursor interactive (no -p headless flag)
	optsCur, _, err := BuildPTYLaunchOptions(RunSpec{
		StationID:      domain.StationCursor,
		ExecutablePath: "cursor-agent",
		WorkDir:        `D:\repo`,
		PermissionMode: domain.PermReadOnly,
	}, "cur-42", 120, 36)
	if err != nil || slices.Contains(optsCur.Args, "-p") || !slices.Contains(optsCur.Args, "--resume") || !slices.Contains(optsCur.Args, "ask") {
		t.Fatalf("unexpected cursor interactive args: %v err=%v", optsCur.Args, err)
	}

	// 5. DeepSeek Harness interactive + env override
	optsDSH, _, err := BuildPTYLaunchOptions(RunSpec{
		StationID:      domain.StationDeepSeekHarness,
		ExecutablePath: "dsh.exe",
		Model:          "deepseek-reasoner",
		StationOverride: domain.StationOverride{
			APIKey: "test-key-xyz",
		},
	}, "", 120, 36)
	if err != nil || slices.Contains(optsDSH.Args, "acp") || !slices.Contains(optsDSH.Args, "--model") {
		t.Fatalf("unexpected dsh interactive args: %v err=%v", optsDSH.Args, err)
	}
	foundKey := false
	for _, kv := range optsDSH.Env {
		if kv == "DEEPSEEK_API_KEY=test-key-xyz" {
			foundKey = true
		}
	}
	if !foundKey {
		t.Fatalf("expected DEEPSEEK_API_KEY in dsh PTY env")
	}
}

func TestLocalTranscriptTailerDualViewAllThree(t *testing.T) {
	// 1. Claude incremental JSONL tailing -> USER, THINK, CMD, TOOL, OUT + TurnDone
	claudeRoot := t.TempDir()
	projDir := filepath.Join(claudeRoot, "D--repo")
	_ = os.MkdirAll(projDir, 0o755)
	claudeSID := "11111111-2222-3333-4444-555555555555"
	claudeFile := filepath.Join(projDir, claudeSID+".jsonl")
	_ = os.WriteFile(claudeFile, []byte(strings.Join([]string{
		`{"type":"user","sessionId":"`+claudeSID+`","message":{"role":"user","content":"修复登录接口"}}`,
		`{"type":"assistant","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"thinking","thinking":"先查一下登录代码"},{"type":"tool_use","name":"Bash","input":{"command":"go test ./..."}}]}}`,
	}, "\n")+"\n"), 0o600)

	ct := newLocalTranscriptTailer(domain.StationClaude, "t1", `D:\repo`, claudeSID, time.Now().Add(-time.Second))
	ct.claudeRoot = claudeRoot
	d1 := ct.Poll("run1", false)
	if len(d1.Steps) != 3 || d1.Steps[0].Kind != "USER" || d1.Steps[1].Kind != "THINK" || d1.Steps[2].Kind != "CMD" || d1.TurnDone {
		t.Fatalf("unexpected claude poll 1: %+v", d1)
	}
	// Append tool_result block (MUST NOT become a fake USER step!) + final end_turn reply
	f, _ := os.OpenFile(claudeFile, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":"PASS ok starhelm"}]}}` + "\n")
	_, _ = f.WriteString(`{"type":"assistant","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"登录接口已修复并通过单测。"}]}}` + "\n")
	_ = f.Close()
	d2 := ct.Poll("run1", false)
	if !d2.TurnDone || len(d2.Steps) != 1 || d2.Steps[0].Kind != "OUT" || !strings.Contains(d2.LastReply, "登录接口已修复") {
		t.Fatalf("unexpected claude poll 2 (tool_result must not emit USER step): %+v", d2)
	}

	// 2. Codex incremental rollout JSONL tailing -> SessionID discovery + CMD + OUT + TurnDone
	codexRoot := t.TempDir()
	dayDir := filepath.Join(codexRoot, time.Now().Format("2006"), time.Now().Format("01"), time.Now().Format("02"))
	_ = os.MkdirAll(dayDir, 0o755)
	codexFile := filepath.Join(dayDir, "rollout-2026-12-01-aaaa.jsonl")
	_ = os.WriteFile(codexFile, []byte(strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"codex-sid-77","cwd":"D:\\repo"}}`,
		`{"type":"event_msg","payload":{"type":"task_started"}}`,
		`{"type":"response_item","payload":{"type":"local_shell_call","action":{"command":["git","status"]}}}`,
		`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"Codex 已完成排查。"}}`,
	}, "\n")+"\n"), 0o600)

	xt := newLocalTranscriptTailer(domain.StationCodex, "t2", `D:\repo`, "", time.Now().Add(-time.Second))
	xt.codexRoot = codexRoot
	xd := xt.Poll("run2", false)
	if xd.SessionID != "codex-sid-77" || !xd.TurnDone || len(xd.Steps) != 2 || xd.Steps[0].Kind != "CMD" || xd.Steps[1].Kind != "OUT" {
		t.Fatalf("unexpected codex poll: %+v", xd)
	}

	// 3. Antigravity (agy) transcript JSONL tailing -> USER + TOOL + OUT + TurnDone
	agyRoot := t.TempDir()
	agyConv := "conv-agy-88"
	agyLogDir := filepath.Join(agyRoot, agyConv, ".system_generated", "logs")
	_ = os.MkdirAll(agyLogDir, 0o755)
	_ = os.WriteFile(filepath.Join(agyLogDir, "transcript.jsonl"), []byte(strings.Join([]string{
		`{"type":"USER_INPUT","content":"<USER_REQUEST>检查构建脚本</USER_REQUEST>"}`,
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_file","args":{"Path":"scripts/build.ps1"}}]}`,
		`{"type":"PLANNER_RESPONSE","content":"构建脚本检查完毕。"}`,
	}, "\n")+"\n"), 0o600)

	at := newLocalTranscriptTailer(domain.StationAgy, "t3", `D:\repo`, agyConv, time.Now().Add(-time.Second))
	at.agyRoot = agyRoot
	ad := at.Poll("run3", false)
	if !ad.TurnDone || len(ad.Steps) != 3 || ad.Steps[0].Kind != "USER" || ad.Steps[0].Title != "检查构建脚本" || ad.Steps[1].Kind != "TOOL" || ad.Steps[2].Kind != "OUT" {
		t.Fatalf("unexpected agy poll: %+v", ad)
	}
}

type fakePTYProcess struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (f *fakePTYProcess) Read([]byte) (int, error)          { return 0, io.EOF }
func (f *fakePTYProcess) Write(p []byte) (int, error)       { f.mu.Lock(); defer f.mu.Unlock(); return f.buf.Write(p) }
func (f *fakePTYProcess) Close() error                      { return nil }
func (f *fakePTYProcess) Resize(int, int) error             { return nil }
func (f *fakePTYProcess) Wait() (int, error)                { return 0, nil }
func (f *fakePTYProcess) GracefulStop(time.Duration) error  { return nil }
func (f *fakePTYProcess) Kill() error                       { return nil }
func (f *fakePTYProcess) PID() int                          { return 42 }
func (f *fakePTYProcess) Written() string                   { f.mu.Lock(); defer f.mu.Unlock(); return f.buf.String() }
func (f *fakePTYProcess) Reset()                            { f.mu.Lock(); defer f.mu.Unlock(); f.buf.Reset() }

func TestPTYSessionUnifiedSSOTAndCheckpointParity(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "transcript.jsonl")
	entries := []map[string]any{
		{"type": "USER_INPUT", "content": "<USER_REQUEST>\n检查 Claude 与反重力统一终端体验\n</USER_REQUEST>"},
		{"type": "PLANNER_RESPONSE", "content": "已完成排查，发现两处核心差异，请确认落地方案：", "tool_calls": []map[string]any{
			{
				"name": "ask_question",
				"args": map[string]any{
					"questions": []map[string]any{
						{
							"question":        "需要开启哪些功能？",
							"is_multi_select": true,
							"options":         []string{"统一终端渲染", "统一问询弹窗", "自动隐藏已拦截问询"},
						},
					},
				},
			},
		}},
	}
	var sb strings.Builder
	for _, e := range entries {
		b, _ := json.Marshal(e)
		sb.Write(b)
		sb.WriteByte('\n')
	}
	if err := os.WriteFile(logPath, []byte(sb.String()), 0o644); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	taskID := "tsk_pty_unified_1"
	ClearOrcaTranscriptCacheForKey(taskID)
	defer ClearOrcaTranscriptCacheForKey(taskID)

	// 1. ResolveOrcaTranscriptScreenByPath produces clean SSOT output (zero duplication + live footer preserved)
	rule := strings.Repeat("─", 72)
	liveVT := strings.Join([]string{
		"  已完成排查，发现两处核心差异，请确认落地方案：",
		"⠇ Waiting for confirmation.... 3s",
		rule,
		">",
		rule,
		"esc to cancel   auto · Claude Sonnet · high",
	}, "\n")
	ssotScr, ok := ResolveOrcaTranscriptScreenByPath(context.Background(), taskID, logPath, liveVT)
	if !ok || ssotScr == "" {
		t.Fatalf("expected ResolveOrcaTranscriptScreenByPath hit")
	}
	if cnt := strings.Count(ssotScr, "已完成排查，发现两处核心差异，请确认落地方案："); cnt != 1 {
		t.Fatalf("expected prose exactly once, got %d:\n%s", cnt, ssotScr)
	}
	if !strings.Contains(ssotScr, "Waiting for confirmation.... 3s") || !strings.Contains(ssotScr, "esc to cancel") {
		t.Fatalf("expected live dock preserved:\n%s", ssotScr)
	}

	// 2. extractTranscriptWaitingQuestionFromFile recovers rich Context + MultiSelect + Options
	tq := extractTranscriptWaitingQuestionFromFile(logPath, 0)
	if !tq.MultiSelect || len(tq.Options) != 3 || !strings.Contains(tq.Context, "发现两处核心差异") {
		t.Fatalf("expected full Context + MultiSelect + 3 options from transcript, got %+v", tq)
	}

	// 3. ptySession.ReplyCheckpointOptions matches Orca's relative cursor nav, multi-select toggles, and Write-in!
	fp := &fakePTYProcess{}
	vt := pty.NewVTScreen(120, 36, 100)
	sess := &ptySession{
		spec:         RunSpec{TaskID: taskID, StationID: domain.StationAgy},
		emit:         func(AgentEvent) {},
		proc:         fp,
		vt:           vt,
		alive:        true,
		turnActive:   true,
		screenNotify: make(chan struct{}, 1),
		ctrlEvCh:     make(chan AgentEvent, 16),
	}

	// 3a. Multi-select: cursor on #1 ([ ]), select #1 and #3 -> Space, Down, Down, Space, Enter
	vt.Write([]byte("\x1b[2J\x1b[HQuestion 1/1: 需要开启哪些功能？\r\n> 1. [ ] 统一终端渲染\r\n  2. [ ] 统一问询弹窗\r\n  3. [ ] 自动隐藏已拦截问询\r\n  ↑/↓ Navigate · Space to toggle · enter Submit\r\n"))
	if err := sess.ReplyCheckpointOptions(context.Background(), []string{"统一终端渲染", "自动隐藏已拦截问询"}, "", ""); err != nil {
		t.Fatalf("multi-select reply failed: %v", err)
	}
	if got := fp.Written(); got != " \x1b[B\x1b[B \r" {
		t.Fatalf("unexpected multi-select keystrokes: %q", got)
	}

	// 3b. Single-select: cursor already on #2, select #1 -> Up, Enter
	fp.Reset()
	vt.Write([]byte("\x1b[2J\x1b[HQuestion 1/2: 选哪个方案？\r\n  1. 方案 A\r\n> 2. 方案 B\r\n  3. Write-in...\r\n  ↑/↓ Navigate · enter Select · esc Skip\r\n"))
	if err := sess.ReplyCheckpointOptions(context.Background(), []string{"方案 A"}, "", ""); err != nil {
		t.Fatalf("single-select reply failed: %v", err)
	}
	if got := fp.Written(); got != "\x1b[A\r" {
		t.Fatalf("unexpected single-select relative keystrokes: %q", got)
	}

	// 3c. Custom Write-in: cursor on #2 -> Down to #3 (Write-in...), Enter, send custom text + Enter
	// Also verify fallback resolves extraText even when fallbackCombined is empty!
	fp.Reset()
	if err := sess.ReplyCheckpointOptions(context.Background(), nil, "自定义补充说明", ""); err != nil {
		t.Fatalf("write-in reply failed: %v", err)
	}
	if got := fp.Written(); !strings.HasPrefix(got, "\x1b[B\r") || !strings.Contains(got, "自定义补充说明") {
		t.Fatalf("unexpected write-in sequence: %q", got)
	}

	// 3d. Short option label (<6 runes) matching decorated "(Recommended)" VT option + activeCPID reset (while preserving lastCheckpointSig so Q1 doesn't re-pop!)
	fp.Reset()
	sess.activeCPID = "cp_old_q1"
	sess.lastCheckpointSig = "sig_q1"
	vt.Write([]byte("\x1b[2J\x1b[HQuestion 1/2: 选哪个？\r\n> 1. 方案A (Recommended)\r\n  2. 方案B\r\n  ↑/↓ Navigate · enter Select · esc Skip\r\n"))
	if err := sess.ReplyCheckpointOptions(context.Background(), []string{"方案A"}, "", ""); err != nil {
		t.Fatalf("short label reply failed: %v", err)
	}
	if got := fp.Written(); got != "\r" {
		t.Fatalf("expected direct Enter on short decorated option, got %q", got)
	}
	if sess.activeCPID != "" {
		t.Fatalf("expected activeCPID cleared after successful checkpoint reply so Question 2/2 gets fresh ID, got %q", sess.activeCPID)
	}
	if sess.lastCheckpointSig != "sig_q1" {
		t.Fatalf("expected lastCheckpointSig preserved so still-visible Q1 stays deduplicated, got %q", sess.lastCheckpointSig)
	}

	// 4. PlainScreen() preserves SSOT snapshot instead of clobbering with raw VT viewport
	sess.lastScreenSnapshot = "> 第一轮提问\n\n第一轮完整 SSOT 输出"
	if got := sess.PlainScreen(); got != sess.lastScreenSnapshot {
		t.Fatalf("expected PlainScreen() to return preserved SSOT snapshot, got %q", got)
	}
	if name := ptyStationDisplayName(domain.StationClaude); name != "Claude Code" {
		t.Fatalf("expected Claude Code display name, got %q", name)
	}
}

func TestPTYWriteRawTier1ImmediateTurnActiveAndSafetyFallback(t *testing.T) {
	fp := &fakePTYProcess{}
	vt := pty.NewVTScreen(120, 36, 100)
	var mu sync.Mutex
	var events []AgentEvent
	sess := &ptySession{
		spec:         RunSpec{TaskID: "tsk_tier1_raw", StationID: domain.StationClaude},
		emit:         func(ev AgentEvent) { mu.Lock(); events = append(events, ev); mu.Unlock() },
		proc:         fp,
		vt:           vt,
		tailer:       newLocalTranscriptTailer(domain.StationClaude, "tsk_tier1_raw", t.TempDir(), "nonexistent-sid", time.Now()),
		alive:        true,
		turnActive:   false,
		lastOutputAt: time.Now().Add(-5 * time.Second),
		screenNotify: make(chan struct{}, 1),
		syncNotify:   make(chan struct{}, 1),
		ctrlEvCh:     make(chan AgentEvent, 16),
		ctrlEvDone:   make(chan struct{}),
	}
	go func() {
		defer close(sess.ctrlEvDone)
		for ev := range sess.ctrlEvCh {
			sess.emit(ev)
		}
	}()
	defer sess.closeCtrlEvents()

	// 1. Empty Enter, arrow navigation + Enter, and /model slash command MUST NOT arm turnActive
	if err := sess.WriteRaw([]byte("\r")); err != nil {
		t.Fatalf("WriteRaw empty enter: %v", err)
	}
	if err := sess.WriteRaw([]byte("\x1b[A\x1b[B\r")); err != nil {
		t.Fatalf("WriteRaw arrows+enter: %v", err)
	}
	if err := sess.WriteRaw([]byte("/model\r")); err != nil {
		t.Fatalf("WriteRaw slash cmd: %v", err)
	}
	if sess.IsTurnActive() {
		t.Fatalf("expected empty/arrow/slash inputs NOT to arm turnActive")
	}

	// 2. Bracketed paste with CJK text + Enter MUST immediately arm turnActive, emit EventTurnActive, and wake syncNotify
	if err := sess.WriteRaw([]byte("\x1b[200~继续排查列表刷新慢的问题\x1b[201~\r")); err != nil {
		t.Fatalf("WriteRaw bracketed prompt: %v", err)
	}
	if !sess.IsTurnActive() {
		t.Fatalf("expected Tier-1 WriteRaw prompt submit to immediately arm turnActive")
	}
	select {
	case <-sess.syncNotify:
	default:
		t.Fatalf("expected syncNotify to be woken immediately on prompt submit")
	}
	deadline := time.Now().Add(time.Second)
	for {
		mu.Lock()
		gotActive := len(events) > 0 && events[0].Kind == EventTurnActive
		mu.Unlock()
		if gotActive {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected EventTurnActive emitted promptly, got %+v", events)
		}
		time.Sleep(10 * time.Millisecond)
	}

	// 3. Safety fallback: if optimistic Tier-1 activation sees no transcript activity after 8s and screen sits at idle prompt, settle cleanly
	vt.Write([]byte("All done.\r\n❯ \r\n"))
	sess.mu.Lock()
	sess.optimisticTurnAt = time.Now().Add(-9 * time.Second)
	sess.lastOutputAt = time.Now().Add(-4 * time.Second)
	sess.mu.Unlock()
	sess.pollDualViewChannels(false)
	if sess.IsTurnActive() {
		t.Fatalf("expected optimistic Tier-1 turnActive to safely fall back to idle after 8s quiet at prompt")
	}
}

func TestPTYConsecutiveUserStepsDeduplicateAndQueuedHold(t *testing.T) {
	sess := &ptySession{}
	now := time.Now()
	sess.mu.Lock()
	sess.recordSentUserLocked("第一条连续消息", now)
	sess.recordSentUserLocked("第二条连续消息", now.Add(50*time.Millisecond))
	sess.recordSentUserLocked("第三条连续消息", now.Add(100*time.Millisecond))
	sess.mu.Unlock()

	// All 3 consecutive sends must deduplicate once each in FIFO order (not overwrite #1/#2)
	for _, msg := range []string{"第一条连续消息", "第二条连续消息", "第三条连续消息"} {
		if !sess.isDuplicateRecentUserStep(msg) {
			t.Fatalf("expected %q recognized as duplicate recent user step", msg)
		}
	}
	// Second check for an already-consumed message must return false
	if sess.isDuplicateRecentUserStep("第一条连续消息") {
		t.Fatalf("expected consumed user step not to deduplicate twice")
	}
}

func TestLooksLikeWorkspaceTrustPromptAndPromptReady(t *testing.T) {
	trustTail := []string{
		"Quick safety check: Is this a project you created or one you trust?",
		"❯ 1. Yes, I trust this folder",
		"  2. No, exit",
		"Enter to confirm · Esc to cancel",
	}
	if !looksLikeWorkspaceTrustPrompt(trustTail) {
		t.Fatalf("expected Claude folder trust dialog to be recognized")
	}
	if workspaceTrustNeedsDownArrow(trustTail) {
		t.Fatalf("expected Yes-first trust menu NOT to need Down arrow")
	}
	noFirstTrustTail := []string{
		"Claude Code'll be able to read, edit, and execute files here.",
		"Security guide",
		"> No, exit",
		"  Yes, I trust this folder",
		"Enter to confirm · Esc to cancel",
	}
	if !looksLikeWorkspaceTrustPrompt(noFirstTrustTail) {
		t.Fatalf("expected No-first Claude trust dialog to be recognized")
	}
	if !workspaceTrustNeedsDownArrow(noFirstTrustTail) {
		t.Fatalf("expected No-first Claude trust menu to require Down arrow before Enter")
	}
	addDirTrustTail := []string{
		"Add directory to workspace?",
		"> No, start without it",
		"  Yes, add it",
		"To add it, press ↓ to Yes, then Enter",
	}
	if !looksLikeWorkspaceTrustPrompt(addDirTrustTail) {
		t.Fatalf("expected Claude --add-dir trust dialog to be recognized")
	}
	if !workspaceTrustNeedsDownArrow(addDirTrustTail) {
		t.Fatalf("expected Claude --add-dir trust dialog to require Down arrow before Enter")
	}
	if looksLikeInteractivePromptReady(addDirTrustTail) {
		t.Fatalf("--add-dir trust dialog must NOT be mistaken for ready chat prompt")
	}
	if looksLikeInteractivePromptReady(trustTail) {
		t.Fatalf("folder trust dialog must NOT be mistaken for ready chat prompt")
	}
	readyTail := []string{
		"Claude Code v2.1",
		"❯ ",
		"? for shortcuts",
	}
	if looksLikeWorkspaceTrustPrompt(readyTail) {
		t.Fatalf("normal chat prompt must not match trust dialog")
	}
	if !looksLikeInteractivePromptReady(readyTail) {
		t.Fatalf("normal chat prompt must be recognized as ready")
	}
	cleaned := extractCleanTailSummary([]string{
		"Enter to confirm · Esc to cancel",
		"Claude Code didn't start because this folder isn't trusted.",
		"? for shortcuts",
	})
	if strings.Contains(strings.ToLower(cleaned), "enter to confirm") || !strings.Contains(cleaned, "folder isn't trusted") {
		t.Fatalf("expected clean tail summary without TUI keyhints, got %q", cleaned)
	}
	stripped := stripPastedContentTags("<pasted_content id=\"12b4\">\n请排查 API 网关 504\n</pasted_content id=\"12b4\">")
	if stripped != "请排查 API 网关 504" {
		t.Fatalf("expected pasted_content tags stripped cleanly, got %q", stripped)
	}
	codexLoadingTail := []string{
		"  >_ OpenAI Codex (v0.174.0-alpha.17)",
		"     loading",
		"› Ask Codex to do anything",
		"  ? for shortcuts",
	}
	if !looksLikeSplashLoading(codexLoadingTail) {
		t.Fatalf("expected Codex splash loading line to be recognized")
	}
	if looksLikeInteractivePromptReady(codexLoadingTail) {
		t.Fatalf("Codex still showing 'loading' must NOT be treated as prompt-ready")
	}
	codexIdleTail := []string{
		"OpenAI Codex (v0.174.0)",
		"› Ask Codex to do anything",
		"  ? for shortcuts",
	}
	if !looksLikeInteractivePromptReady(codexIdleTail) {
		t.Fatalf("expected Codex › Ask Codex prompt to be recognized as ready")
	}
	if !looksLikeEmptyIdlePrompt(codexIdleTail) {
		t.Fatalf("expected Codex idle placeholder prompt to be recognized as empty idle prompt")
	}
	if looksLikeEmptyIdlePrompt([]string{"› 分析缓存穿透方案", "正在思考..."}) {
		t.Fatalf("active prompt with user input must NOT be mistaken for empty idle prompt")
	}
	codexMultiTurn := strings.Join([]string{
		"› 请补充 1 条 watchdog 续期注意事项",
		"• watchdog 续期须与持锁协程同生命周期。",
		"Worked for 3s · 10:43",
		"› Ask Codex to do anything",
		"  ← for agents · ? for shortcuts",
	}, "\n")
	if IsOrcaTUIPickerScreen(codexMultiTurn) {
		t.Fatalf("multi-turn Codex conversation with two › lines must NOT false-trigger IsOrcaTUIPickerScreen")
	}
}

func TestPTYAgyBackgroundTaskDefersCompletionUntilWakeupFinishes(t *testing.T) {
	agyRoot := t.TempDir()
	convID := "conv-agy-bg-task-1"
	logDir := filepath.Join(agyRoot, convID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	logPath := filepath.Join(logDir, "transcript.jsonl")

	writeLines := func(appendMode bool, lines ...string) {
		flag := os.O_CREATE | os.O_WRONLY
		if appendMode {
			flag |= os.O_APPEND
		} else {
			flag |= os.O_TRUNC
		}
		f, err := os.OpenFile(logPath, flag, 0o600)
		if err != nil {
			t.Fatalf("open transcript: %v", err)
		}
		defer f.Close()
		for _, ln := range lines {
			_, _ = f.WriteString(ln + "\n")
		}
	}

	// Step 1: Antigravity launches a background shell task (GENERIC status=RUNNING) and yields its turn
	// with an interim progress message while `1 task(s) · /tasks` and `● [00:44:09] ... running` remain live on screen!
	writeLines(false,
		`{"type":"USER_INPUT","content":"<USER_REQUEST>每日更新 oona 云侧目录清单</USER_REQUEST>"}`,
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"run_command","args":{"CommandLine":"ego-browser.exe nodejs"}}]}`,
		`{"type":"GENERIC","status":"RUNNING","content":"Tool is running as a background task with task id: conv-agy-bg-task-1/task-57"}`,
		`{"type":"PLANNER_RESPONSE","status":"DONE","content":"正在读取「oona云侧」下各子目录及文档内容，完成后将继续检查其余挂载链接。"}`,
	)

	fp := &fakePTYProcess{}
	vt := pty.NewVTScreen(120, 36, 100)
	vt.Write([]byte(strings.Join([]string{
		"正在读取「oona云侧」下各子目录及文档内容，完成后将继续检查其余挂载链接。",
		strings.Repeat("─", 80),
		"> Auto mode: edits & safe commands auto-approved (shift+tab to cycle)",
		"",
		"  ● [00:44:09] [Console]::OutputEncoding = [Text.Encoding]::UTF8; cmd /c 'chcp 65001 >nul && \"C:\\Program File... running",
		"",
		"? for shortcuts                                                         auto · Gemini 4 Neon · high · 1 task(s) · /tasks",
	}, "\r\n")))

	tailer := newLocalTranscriptTailer(domain.StationAgy, "auto_tsk_bg", `D:\repo`, convID, time.Now().Add(-time.Second))
	tailer.agyRoot = agyRoot

	var mu sync.Mutex
	var events []AgentEvent
	sess := &ptySession{
		spec:         RunSpec{TaskID: "auto_tsk_bg", RunID: "run_bg_1", StationID: domain.StationAgy},
		runID:        "run_bg_1",
		emit:         func(ev AgentEvent) { mu.Lock(); events = append(events, ev); mu.Unlock() },
		proc:         fp,
		vt:           vt,
		tailer:       tailer,
		alive:        true,
		turnActive:   true,
		screenNotify: make(chan struct{}, 1),
		syncNotify:   make(chan struct{}, 1),
		ctrlEvCh:     make(chan AgentEvent, 32),
		ctrlEvDone:   make(chan struct{}),
	}
	go func() {
		defer close(sess.ctrlEvDone)
		for ev := range sess.ctrlEvCh {
			sess.emit(ev)
		}
	}()
	defer sess.closeCtrlEvents()

	// Screen detector must recognize `1 task(s) · /tasks` & running bg task as live execution!
	if !orcaScreenShowsLiveExecution(vt.TailLines(24)) {
		t.Fatalf("expected orcaScreenShowsLiveExecution=true for active Antigravity background task screen")
	}
	if looksLikeTier2IdlePrompt(vt.TailLines(12)) {
		t.Fatalf("expected looksLikeTier2IdlePrompt=false while 1 task(s) · /tasks is active")
	}

	// Poll 1: MUST NOT emit EventCompleted; task must stay turnActive with pendingBgDone=true!
	sess.pollDualViewChannels(false)
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	for _, ev := range events {
		if ev.Kind == EventCompleted {
			mu.Unlock()
			t.Fatalf("premature EventCompleted emitted while background task was still running: %+v", ev)
		}
	}
	mu.Unlock()
	if !sess.IsTurnActive() {
		t.Fatalf("expected session to remain turnActive while waiting for background task wakeup")
	}

	// Step 2: Background task completes -> Antigravity receives SYSTEM_MESSAGE wakeup, runs follow-up, and produces final report!
	vt.Write([]byte("\x1b[2J\x1b[H已完成目录清单更新：\r\n- 新增 2 条目录\r\n" + strings.Repeat("─", 80) + "\r\n>\r\n? for shortcuts   auto · Gemini 4 Neon · high"))
	writeLines(true,
		`{"type":"SYSTEM_MESSAGE","content":"<SYSTEM_MESSAGE>Background task task-57 finished with exit code 0.</SYSTEM_MESSAGE>"}`,
		`{"type":"PLANNER_RESPONSE","status":"DONE","content":"已完成目录清单更新：\n- 新增 2 条目录"}`,
	)

	sess.pollDualViewChannels(false)
	time.Sleep(50 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	var completed *AgentEvent
	for i := range events {
		if events[i].Kind == EventCompleted {
			completed = &events[i]
		}
	}
	if completed == nil {
		t.Fatalf("expected EventCompleted after wakeup turn finished, got events=%+v", events)
	}
	if !strings.Contains(completed.Summary, "已完成目录清单更新") {
		t.Fatalf("expected final wakeup summary, got %q", completed.Summary)
	}
}

func TestCrossAgentBackgroundTaskDetectionPrecision(t *testing.T) {
	// 1. Live TUI screen detection across Antigravity, Claude Code, Codex, Cursor + multi-line wrapped bg tasks
	liveCases := []struct {
		name  string
		lines []string
	}{
		{"agy_tasks_footer", []string{"? for shortcuts    auto · Gemini 4 Neon · high · 1 task(s) · /tasks"}},
		{"agy_subagents_footer", []string{"? for shortcuts    auto · Gemini 4 Neon · high · 2 subagent(s)"}},
		{"agy_multiline_wrapped_bg", []string{
			">",
			`  ● [19:00:12] $wt = 'D:\repo'; mvn -f pom.xml test`,
			`    -Dtest=ApolloTest ... running`,
			"? for shortcuts   auto · Gemini 4 Neon · high",
		}},
		{"claude_bg_tasks_footer", []string{"  1 background task · ↓ to manage"}},
		{"claude_local_agents", []string{"  2 local agents · ? for shortcuts"}},
		{"claude_bg_shells", []string{"  1 background shell"}},
		{"codex_bg_terminal_ps", []string{"  1 background terminal · /ps   ? for shortcuts"}},
		{"codex_agents_running", []string{"  2 agents running · ? for shortcuts"}},
		{"generic_bg_worker", []string{"  1 background job"}},
	}
	for _, tc := range liveCases {
		if !orcaScreenShowsLiveExecution(tc.lines) {
			t.Fatalf("%s: expected orcaScreenShowsLiveExecution=true, got false for %v", tc.name, tc.lines)
		}
		if looksLikeTier2IdlePrompt(tc.lines) {
			t.Fatalf("%s: expected looksLikeTier2IdlePrompt=false, got true for %v", tc.name, tc.lines)
		}
	}

	// 2. False-positive guards: 0 tasks, Chinese prose, echoed user prompts, clean idle prompts MUST NOT trigger!
	idleCases := []struct {
		name  string
		lines []string
	}{
		{"zero_tasks", []string{">", "? for shortcuts   auto · 0 task(s)"}},
		{"zero_bg_tasks", []string{">", "  0 background tasks"}},
		{"chinese_prose_mentioning_tasks", []string{"已完成 2 tasks 和 1 subagent 的结果汇总。", ">", "? for shortcuts   auto · Gemini 4 Neon · high"}},
		{"echoed_user_prompt", []string{"> 检查 2 background tasks 为什么超时", "? for shortcuts   auto · Gemini 4 Neon · high"}},
		{"clean_idle_agy", []string{"全部验证通过。", ">", "? for shortcuts   auto · Gemini 4 Neon · high"}},
	}
	for _, tc := range idleCases {
		if orcaScreenShowsLiveExecution(tc.lines) {
			t.Fatalf("%s: expected orcaScreenShowsLiveExecution=false (no false positive), got true for %v", tc.name, tc.lines)
		}
	}

	// 3. Claude Code Tier-1 transcript: run_in_background=true defers completion until <task-notification> arrives!
	claudeDir := t.TempDir()
	claudeFile := filepath.Join(claudeDir, "claude-bg.jsonl")
	_ = os.WriteFile(claudeFile, []byte(strings.Join([]string{
		`{"type":"user","sessionId":"cs-1","message":{"role":"user","content":"跑全量单测并总结"}}`,
		`{"type":"assistant","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"tool_use","id":"tu_bg1","name":"Bash","input":{"command":"go test ./...","run_in_background":true}}]}}`,
		`{"type":"assistant","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"单测已在后台启动，完成后立即汇总。"}]}}`,
	}, "\n")+"\n"), 0o600)
	ct := newLocalTranscriptTailer(domain.StationClaude, "t_cl", `D:\repo`, "cs-1", time.Now().Add(-time.Second))
	ct.filePath = claudeFile
	cd1 := ct.Poll("r1", false)
	if !cd1.TurnDone || !cd1.PendingBackgroundWork {
		t.Fatalf("Claude run_in_background must mark PendingBackgroundWork=true on interim end_turn: %+v", cd1)
	}
	fCl, _ := os.OpenFile(claudeFile, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = fCl.WriteString(strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":"<task-notification><task-id>tu_bg1</task-id><status>completed</status></task-notification>"}}`,
		`{"type":"assistant","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"全量单测全部通过。"}]}}`,
	}, "\n") + "\n")
	_ = fCl.Close()
	cd2 := ct.Poll("r1", false)
	if !cd2.TurnDone || cd2.PendingBackgroundWork {
		t.Fatalf("Claude completion after <task-notification> must clear PendingBackgroundWork: %+v", cd2)
	}
	for _, st := range cd2.Steps {
		if st.Kind == "USER" && strings.Contains(st.Title, "task-notification") {
			t.Fatalf("Claude <task-notification> must NOT leak as a fake USER bubble: %+v", st)
		}
	}

	// 4. Codex Tier-1 transcript: spawn_agent / background session defers completion until closed!
	codexDir := t.TempDir()
	codexFile := filepath.Join(codexDir, "codex-bg.jsonl")
	_ = os.WriteFile(codexFile, []byte(strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"cx-1"}}`,
		`{"type":"response_item","payload":{"type":"function_call","call_id":"call_1","name":"exec_command","arguments":"{\"cmd\":\"npm run build\"}"}}`,
		`{"type":"response_item","payload":{"type":"function_call_output","call_id":"call_1","output":"Process running with session ID 4201"}}`,
		`{"type":"event_msg","payload":{"type":"task_complete","last_agent_message":"构建已在后台运行。"}}`,
	}, "\n")+"\n"), 0o600)
	xt := newLocalTranscriptTailer(domain.StationCodex, "t_cx", `D:\repo`, "cx-1", time.Now().Add(-time.Second))
	xt.filePath = codexFile
	xd1 := xt.Poll("r2", false)
	if !xd1.TurnDone || !xd1.PendingBackgroundWork {
		t.Fatalf("Codex background session must mark PendingBackgroundWork=true: %+v", xd1)
	}

	// 5. Antigravity multi-task tracking (2 concurrent bg tasks + IsDaemon cron must NOT block!)
	agyDir := t.TempDir()
	agyFile := filepath.Join(agyDir, "transcript.jsonl")
	_ = os.WriteFile(agyFile, []byte(strings.Join([]string{
		`{"type":"USER_INPUT","content":"<USER_REQUEST>并行扫描两个目录</USER_REQUEST>"}`,
		`{"type":"GENERIC","status":"RUNNING","content":"Tool is running as a background task with task id: conv/task-1"}`,
		`{"type":"GENERIC","status":"RUNNING","content":"Tool is running as a background task with task id: conv/task-2"}`,
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"schedule","args":{"CronExpression":"0 9 * * *","IsDaemon":true,"Prompt":"daily"}}]}`,
		`{"type":"SYSTEM_MESSAGE","content":"<SYSTEM_MESSAGE>Task id \"conv/task-1\" finished with exit code 0.</SYSTEM_MESSAGE>"}`,
		`{"type":"PLANNER_RESPONSE","status":"DONE","content":"task-1 已完成，继续等待 task-2。"}`,
	}, "\n")+"\n"), 0o600)
	at := newLocalTranscriptTailer(domain.StationAgy, "t_ag", `D:\repo`, "conv", time.Now().Add(-time.Second))
	at.filePath = agyFile
	ad1 := at.Poll("r3", false)
	if !ad1.TurnDone || !ad1.PendingBackgroundWork {
		t.Fatalf("Antigravity with task-2 still running must keep PendingBackgroundWork=true even after task-1 finished: %+v", ad1)
	}
	fAg, _ := os.OpenFile(agyFile, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = fAg.WriteString(strings.Join([]string{
		`{"type":"SYSTEM_MESSAGE","content":"<SYSTEM_MESSAGE>Task id \"conv/task-2\" finished with exit code 0.</SYSTEM_MESSAGE>"}`,
		`{"type":"PLANNER_RESPONSE","status":"DONE","content":"两个目录全部扫描完毕。"}`,
	}, "\n") + "\n")
	_ = fAg.Close()
	ad2 := at.Poll("r3", false)
	if !ad2.TurnDone || ad2.PendingBackgroundWork {
		t.Fatalf("Antigravity after BOTH task-1 and task-2 finished (leaving only IsDaemon cron) must clear PendingBackgroundWork: %+v", ad2)
	}
}

func TestSplitOrcaScreenFooterStripsTruncatedTokenMeterAndCursorResidue(t *testing.T) {
	lines := []string{
		"  ✓ 打开钉钉知识库并检查登录态",
		"  ● 遍历各级目录与文档内容",
		"                 8",
		"                 8             79.7K/1.0M (17.1",
	}
	mainLines, footerLines := splitOrcaScreenFooter(lines)
	if len(mainLines) != 2 {
		t.Fatalf("expected 2 clean checklist lines in mainLines, got %d: %#v (footer=%#v)", len(mainLines), mainLines, footerLines)
	}
	for _, ln := range mainLines {
		if strings.Contains(ln, "79.7K/1.0M") || strings.TrimSpace(ln) == "8" {
			t.Fatalf("leaked TUI status residue into mainLines: %#v", mainLines)
		}
	}
	if !isOrcaFooterOrChrome("79.7K/1.0M (17.1") || !isOrcaFooterOrChrome("8   79.7K/1.0M (17.1%)") {
		t.Fatalf("expected truncated and full token-meter lines to match isOrcaFooterOrChrome")
	}
	// Normal prose with numbers or short indented code must NOT be stripped.
	if isOrcaFooterOrChrome("本次升级将并发上限从 10K/s 提升至 20K/s，整体稳定。") {
		t.Fatalf("Chinese prose sentence must NOT be misclassified as TUI footer chrome")
	}
}

func TestDeliverInitialPromptFastAbortCancellation(t *testing.T) {
	t.Run("abort_during_boot_wait", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fp := &fakePTYProcess{}
		sess := &ptySession{
			spec:         RunSpec{TaskID: "t_abort_boot", StationID: domain.StationClaude},
			emit:         func(AgentEvent) {},
			proc:         fp,
			vt:           pty.NewVTScreen(120, 36, 100),
			alive:        true,
			ctx:          ctx,
			cancel:       cancel,
			screenNotify: make(chan struct{}, 1),
			ctrlEvCh:     make(chan AgentEvent, 16),
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			sess.deliverInitialPrompt("执行回归检查", false)
		}()
		time.Sleep(20 * time.Millisecond)
		start := time.Now()
		if err := sess.Abort(); err != nil {
			t.Fatalf("Abort failed: %v", err)
		}
		select {
		case <-done:
			if elapsed := time.Since(start); elapsed > 300*time.Millisecond {
				t.Fatalf("deliverInitialPrompt took too long to exit after Abort: %v", elapsed)
			}
		case <-time.After(1 * time.Second):
			t.Fatal("deliverInitialPrompt did not exit promptly after Abort during boot wait")
		}
		if got := fp.Written(); got != "" {
			t.Fatalf("expected no prompt written after abort during boot wait, got %q", got)
		}
	})

	t.Run("abort_during_post_send_retry_wait", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		fp := &fakePTYProcess{}
		vt := pty.NewVTScreen(120, 36, 100)
		vt.Write([]byte("Claude Code\r\n> \r\n"))
		sess := &ptySession{
			spec:            RunSpec{TaskID: "t_abort_retry", StationID: domain.StationClaude},
			emit:            func(AgentEvent) {},
			proc:            fp,
			vt:              vt,
			alive:           true,
			turnOutputBytes: 32,
			lastOutputAt:    time.Now().Add(-2 * time.Second),
			ctx:             ctx,
			cancel:          cancel,
			screenNotify:    make(chan struct{}, 1),
			ctrlEvCh:        make(chan AgentEvent, 16),
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			sess.deliverInitialPrompt("执行快速中断测试", false)
		}()
		// Wait for initial prompt send so deliverInitialPrompt enters the 2400ms retryWait sleep.
		deadline := time.Now().Add(1 * time.Second)
		for time.Now().Before(deadline) {
			if fp.Written() != "" {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		if fp.Written() == "" {
			t.Fatal("expected initial prompt to be written before testing retry-wait cancellation")
		}
		start := time.Now()
		if err := sess.GracefulQuit(); err != nil {
			t.Fatalf("GracefulQuit failed: %v", err)
		}
		select {
		case <-done:
			if elapsed := time.Since(start); elapsed > 300*time.Millisecond {
				t.Fatalf("deliverInitialPrompt took too long to exit during 2400ms retryWait: %v", elapsed)
			}
		case <-time.After(1 * time.Second):
			t.Fatal("deliverInitialPrompt blocked on retryWait instead of cancelling immediately")
		}
	})
}
