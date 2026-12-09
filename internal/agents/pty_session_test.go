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

	// 3. Agy resume
	optsAgy, _, err := BuildPTYLaunchOptions(RunSpec{
		StationID:      domain.StationAgy,
		ExecutablePath: "agy.exe",
		PermissionMode: domain.PermAutonomousLocal,
	}, "conv-999", 120, 36)
	if err != nil || !slices.Contains(optsAgy.Args, "--conversation") || !slices.Contains(optsAgy.Args, "conv-999") {
		t.Fatalf("unexpected agy args: %v err=%v", optsAgy.Args, err)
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
