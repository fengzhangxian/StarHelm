package agents

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"starhelm/internal/pty"
)

func TestParseOrcaTerminalSendResp(t *testing.T) {
	// 1. Exit-0 explicit ok:false must be flagged as explicitFail!
	r1 := parseOrcaTerminalSendResp([]byte(`{"ok":false,"error":{"code":"agent_prompt_blocked","message":"menu open"}}`))
	if !r1.hasJSON || !r1.explicitFail || !strings.Contains(r1.errMsg, "agent_prompt_blocked") {
		t.Fatalf("expected explicitFail with agent_prompt_blocked, got %+v", r1)
	}

	// 2. Input accepted without observed submission -> submitted must be false so dirty-composer nudge can run!
	r2 := parseOrcaTerminalSendResp([]byte(`{"ok":true,"result":{"accepted":true,"submitted":false,"submissionState":"queued"}}`))
	if !r2.hasJSON || r2.explicitFail || r2.submitted {
		t.Fatalf("expected accepted+unsubmitted receipt, got %+v", r2)
	}

	// 3. Observed turn start -> submitted must be true!
	r3 := parseOrcaTerminalSendResp([]byte(`{"ok":true,"result":{"submission":{"state":"working"}}}`))
	if !r3.hasJSON || r3.explicitFail || !r3.submitted {
		t.Fatalf("expected submitted receipt, got %+v", r3)
	}

	// 4. Real Orca CLI `result.send.prompt` receipt: input_accepted + turn_started -> submitted=true!
	r4 := parseOrcaTerminalSendResp([]byte(`{"ok":true,"result":{"send":{"accepted":true,"handle":"term_1","prompt":{"requestId":"req_1","stages":["input_accepted","turn_started"],"provider":"antigravity","observation":"observed"}}}}`))
	if !r4.hasJSON || r4.explicitFail || !r4.submitted || !r4.hasPromptReceipt || r4.provider != "antigravity" {
		t.Fatalf("expected real Orca turn_started receipt to mark submitted=true, got %+v", r4)
	}

	// 5. Real Orca CLI `result.send.prompt` receipt without turn_started -> submitted=false + hasPromptReceipt=true!
	r5 := parseOrcaTerminalSendResp([]byte(`{"ok":true,"result":{"send":{"accepted":true,"handle":"term_1","prompt":{"requestId":"req_2","stages":["input_accepted"],"provider":"antigravity","observation":"timeout"}}}}`))
	if !r5.hasJSON || r5.explicitFail || r5.submitted || !r5.hasPromptReceipt || r5.observation != "timeout" {
		t.Fatalf("expected real Orca unsubmitted receipt, got %+v", r5)
	}

	// 6. Real Orca CLI `result.send.accepted=false` -> explicitFail=true!
	r6 := parseOrcaTerminalSendResp([]byte(`{"ok":true,"result":{"send":{"accepted":false,"refusedReason":"permission"}}}`))
	if !r6.hasJSON || !r6.explicitFail || !strings.Contains(r6.errMsg, "permission") {
		t.Fatalf("expected accepted=false to fail explicitly, got %+v", r6)
	}
}

func TestOrcaScreenShowsSubmittedOrWorking(t *testing.T) {
	idleTail := []string{
		"  下一步请确认",
		"  1. 是否现在就开始实现？",
		"────────────────────────────────────────",
		">",
		"────────────────────────────────────────",
		"? for shortcuts        auto · Gemini 4 Neon · high",
	}
	if orcaScreenShowsSubmittedOrWorking(idleTail, "不用再确认了，算法那边已经部署了") {
		t.Fatal("idle screen with empty composer must NOT be treated as submitted/working")
	}
	workingTail := []string{
		"  > 不用再确认了，算法那边已经部署了",
		"⠋ Thinking...",
		"────────────────────────────────────────",
		">",
		"────────────────────────────────────────",
		"esc to cancel          auto · Gemini 4 Neon · high",
	}
	if !orcaScreenShowsSubmittedOrWorking(workingTail, "不用再确认了，算法那边已经部署了") {
		t.Fatal("working screen with esc to cancel / spinner must be detected as submitted/working")
	}
	echoedTail := []string{
		"  > 不用再确认了，算法那边已经部署了，你可以实调用接口验证。",
		"────────────────────────────────────────",
		">",
		"────────────────────────────────────────",
		"? for shortcuts        auto · Gemini 4 Neon · high",
	}
	if !orcaScreenShowsSubmittedOrWorking(echoedTail, "不用再确认了，算法那边已经部署了，你可以实调用接口验证。") {
		t.Fatal("echoed user turn above empty composer must be detected as submitted")
	}
}

func TestOrcaDirtyMatchesSent(t *testing.T) {
	if !orcaDirtyMatchesSent("帮我再检查一下终端渲染逻辑", "帮我再检查一下终端渲染逻辑") {
		t.Fatal("exact CJK match failed")
	}
	if !orcaDirtyMatchesSent("帮我再检查一下终端   渲染逻辑", "帮我再检查一下终端 渲染逻辑") {
		t.Fatal("whitespace-normalized CJK match failed")
	}
	if !orcaDirtyMatchesSent("帮我再检查一下终端渲染逻辑还有没有漏掉的", "帮我再检查一下终端渲染逻辑") {
		t.Fatal("prefix/substring match failed")
	}
	if orcaDirtyMatchesSent("输入消息或 / 查看命令", "帮我再检查一下终端渲染逻辑") {
		t.Fatal("unrelated placeholder must not match")
	}
}

func TestMergeOrcaScreenHistoryANSIAndOverlapDedup(t *testing.T) {
	// 1. ANSI-colored user prompt (`> ...`) must align cleanly via Pass 2 without duplicating the viewport!
	prev := strings.Join([]string{
		"早期的第一轮输出行 1",
		"早期的第一轮输出行 2",
		"早期的第一轮输出行 3",
		"早期的第一轮输出行 4",
		"早期的第一轮输出行 5",
		"早期的第一轮输出行 6",
		"早期的第一轮输出行 7",
		"早期的第一轮输出行 8",
		"早期的第一轮输出行 9",
		"早期的第一轮输出行 10",
		"早期的第一轮输出行 11",
		"\x1b[36m> 请排查连续第二次输入没有给智能体的问题\x1b[0m",
		"好的，我来核实后端发送链路。",
	}, "\n")
	next := strings.Join([]string{
		"\x1b[36m> 请排查连续第二次输入没有给智能体的问题\x1b[0m",
		"好的，我来核实后端发送链路。",
		"已定位到 SendOrcaTerminalInput 未校验回执。",
	}, "\n")
	merged := MergeOrcaScreenHistory(prev, next)
	if cnt := strings.Count(merged, "请排查连续第二次输入没有给智能体的问题"); cnt != 1 {
		t.Fatalf("expected ANSI-colored prompt to appear exactly once, got %d in:\n%s", cnt, merged)
	}
	if !strings.Contains(merged, "早期的第一轮输出行 1") || !strings.Contains(merged, "已定位到 SendOrcaTerminalInput 未校验回执。") {
		t.Fatalf("merged screen dropped earlier or newer content:\n%s", merged)
	}

	// 2. ANSI-colored blinking tool lines & live checklist duplicates collapse cleanly.
	dupLines := []string{
		"\x1b[32m● Ran go test ./...\x1b[0m",
		"\x1b[33m⣿ 1/3 steps · 检查后端链路\x1b[0m",
		"  ⎿ ● 检查 SendTerminalInput",
		"    ○ 检查前端渲染",
		"\x1b[32m● Ran go test ./...\x1b[0m",
		"\x1b[33m⣷ 2/3 steps · 检查前端链路\x1b[0m",
		"  ⎿ ✓ 检查 SendTerminalInput",
		"    ● 检查前端渲染",
	}
	collapsed := collapseOrcaLiveChecklistDuplicates(dupLines)
	joined := strings.Join(collapsed, "\n")
	if strings.Count(joined, "1/3 steps") != 0 || strings.Count(joined, "2/3 steps") != 1 {
		t.Fatalf("expected stale ANSI checklist block to collapse, got:\n%s", joined)
	}
	if strings.Count(joined, "Ran go test ./...") != 1 {
		t.Fatalf("expected duplicated ANSI anchor line to collapse, got:\n%s", joined)
	}

	// 3. Suffix-prefix overlap trim prevents blind append duplication when anchors are short (<8 runes).
	var p3 []string
	for i := 1; i <= 15; i++ {
		p3 = append(p3, "line"+string(rune('a'+i%20)))
	}
	p3 = append(p3, "ok1", "ok2", "ok3")
	n3 := []string{"ok1", "ok2", "ok3", "new4", "new5"}
	m3 := MergeOrcaScreenHistory(strings.Join(p3, "\n"), strings.Join(n3, "\n"))
	if strings.Count(m3, "ok2") != 1 || !strings.Contains(m3, "new5") {
		t.Fatalf("expected suffix-prefix overlap trim without duplicating ok1..ok3, got:\n%s", m3)
	}
}

func TestVTScreenConsumesDCSAndAPCStrings(t *testing.T) {
	vt := pty.NewVTScreen(80, 12, 100)
	// Feed visible text interspersed with DCS (ESC P ... ESC \), APC (ESC _ ... ESC \), and PM (ESC ^ ... ESC \)
	vt.Write([]byte("HELLO\x1bP+q544e\x1b\\ WORLD\x1b_Gi=1,a=q;AAAA\x1b\\!\x1b^private\x1b\\"))
	text := strings.TrimSpace(vt.PlainText(100))
	if text != "HELLO WORLD!" {
		t.Fatalf("expected DCS/APC/PM sequences to be silently consumed, got %q", text)
	}
}

type mockWriteRecord struct {
	data string
	at   time.Time
}

type mockAuditPTYProc struct {
	mu      sync.Mutex
	writes  []mockWriteRecord
	closed  bool
}

func (m *mockAuditPTYProc) Read(_ []byte) (int, error)          { time.Sleep(50 * time.Millisecond); return 0, nil }
func (m *mockAuditPTYProc) Resize(_, _ int) error               { return nil }
func (m *mockAuditPTYProc) Wait() (int, error)                  { return 0, nil }
func (m *mockAuditPTYProc) GracefulStop(_ time.Duration) error  { return nil }
func (m *mockAuditPTYProc) Kill() error                         { return nil }
func (m *mockAuditPTYProc) PID() int                            { return 9999 }
func (m *mockAuditPTYProc) Close() error                        { m.closed = true; return nil }
func (m *mockAuditPTYProc) Write(p []byte) (int, error) {
	m.mu.Lock()
	m.writes = append(m.writes, mockWriteRecord{data: string(p), at: time.Now()})
	m.mu.Unlock()
	return len(p), nil
}

func TestPTYSessionConsecutiveSendsSerializedAndPaced(t *testing.T) {
	proc := &mockAuditPTYProc{}
	sess := &ptySession{
		proc:     proc,
		vt:       pty.NewVTScreen(100, 30, 200),
		alive:    true,
		emit:     func(AgentEvent) {},
		ctrlEvCh: make(chan AgentEvent, 8),
	}

	// Fire two consecutive prompts concurrently (simulating rapid user Enter #1 and Enter #2)
	var wg sync.WaitGroup
	wg.Add(2)
	errCh := make(chan error, 2)
	go func() {
		defer wg.Done()
		errCh <- sess.SendTerminalInput(context.Background(), "第一条连续测试消息", true, false, false)
	}()
	time.Sleep(15 * time.Millisecond)
	go func() {
		defer wg.Done()
		errCh <- sess.SendTerminalInput(context.Background(), "第二条连续测试消息", true, false, false)
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("SendTerminalInput failed: %v", err)
		}
	}

	proc.mu.Lock()
	writes := append([]mockWriteRecord(nil), proc.writes...)
	proc.mu.Unlock()

	// Expect strictly serialized 4 writes: [bracketed prompt 1], [\r], [bracketed prompt 2], [\r]
	if len(writes) != 4 {
		t.Fatalf("expected 4 strictly serialized writes (text1, CR, text2, CR), got %d: %+v", len(writes), writes)
	}
	if !strings.HasPrefix(writes[0].data, "\x1b[200~") || !strings.HasSuffix(writes[0].data, "\x1b[201~") {
		t.Fatalf("expected prompt 1 to use bracketed paste, got %q", writes[0].data)
	}
	if writes[1].data != "\r" || writes[3].data != "\r" {
		t.Fatalf("expected CR after each prompt, got %q and %q", writes[1].data, writes[3].data)
	}
	if !strings.HasPrefix(writes[2].data, "\x1b[200~") || !strings.HasSuffix(writes[2].data, "\x1b[201~") {
		t.Fatalf("expected prompt 2 to use bracketed paste, got %q", writes[2].data)
	}
	// Verify settle delay >= 120ms before each \r AND inter-send pacing >= 150ms between CR1 and prompt2!
	if dt := writes[1].at.Sub(writes[0].at); dt < 120*time.Millisecond {
		t.Fatalf("expected >=120ms settle before CR1, got %v", dt)
	}
	if gap := writes[2].at.Sub(writes[1].at); gap < 150*time.Millisecond {
		t.Fatalf("expected >=150ms inter-send cooldown between CR1 and prompt2, got %v", gap)
	}
	if dt := writes[3].at.Sub(writes[2].at); dt < 120*time.Millisecond {
		t.Fatalf("expected >=120ms settle before CR2, got %v", dt)
	}
	// Verify second send armed mid-turn steer grace so Turn 1 finishing won't freeze Turn 2!
	sess.mu.Lock()
	graceArmed := !sess.steerGraceUntil.IsZero() && time.Now().Before(sess.steerGraceUntil)
	sess.mu.Unlock()
	if !graceArmed {
		t.Fatal("expected mid-turn 2nd send to arm steerGraceUntil")
	}
}

func TestVTScreenStringSTDoesNotBreakOnUTF8Byte9C(t *testing.T) {
	// CJK UTF-8 characters '本'(e6 9c ac), '机'(e6 9c ba), '未'(e6 9c aa), '术'(e6 9c af) all contain byte 0x9c.
	// A DCS/APC payload carrying them must NOT terminate early on 0x9c and leak trailing bytes into visible screen!
	vt := pty.NewVTScreen(80, 10, 50)
	vt.Write([]byte("HEAD\x1bPfoo=本机未术;secret=LEAK_ME\x1b\\TAIL\r\n"))
	got := vt.PlainText(0)
	if strings.Contains(got, "LEAK_ME") || strings.Contains(got, "secret=") {
		t.Fatalf("DCS sequence containing UTF-8 byte 0x9c terminated prematurely and leaked: %q", got)
	}
	if !strings.Contains(got, "HEADTAIL") {
		t.Fatalf("expected HEADTAIL after cleanly swallowing DCS, got %q", got)
	}
}

func TestIsOrcaUnknownFlagErr(t *testing.T) {
	if !isOrcaUnknownFlagErr("error: unknown flag '--wait-submit'", "--wait-submit") {
		t.Fatal("expected unknown --wait-submit flag error to trigger fallback")
	}
	if !isOrcaUnknownFlagErr("unexpected argument '--wait-submit' found", "--wait-submit") {
		t.Fatal("expected clap unexpected argument error to trigger fallback")
	}
	if isOrcaUnknownFlagErr("connection refused", "--wait-submit") {
		t.Fatal("unrelated error must not trigger --wait-submit fallback")
	}
}

func TestIsOrcaWaitSubmitUnsupportedErr(t *testing.T) {
	realPromptDeliveryErr := `{"id":"local","ok":false,"error":{"code":"runtime_unavailable","message":"Orca could not verify prompt-delivery support, so no input was sent"}}`
	if !isOrcaWaitSubmitUnsupportedErr(realPromptDeliveryErr) {
		t.Fatal("expected runtime_unavailable prompt-delivery refusal to trigger fallback without --wait-submit")
	}
	oldHostErr := `{"id":"local","ok":false,"error":{"code":"unsupported","message":"old-host does not support --wait-submit; no input was sent"}}`
	if !isOrcaWaitSubmitUnsupportedErr(oldHostErr) {
		t.Fatal("expected old-host --wait-submit refusal to trigger fallback")
	}
	for _, nonMatch := range []string{
		`{"id":"local","ok":false,"error":{"code":"runtime_unavailable","message":"Orca daemon is not running"}}`,
		`{"id":"local","ok":false,"error":{"code":"agent_prompt_blocked","message":"permission menu open"}}`,
		`timed out waiting for --wait-submit`,
		`connection refused`,
		`terminal not found`,
	} {
		if isOrcaWaitSubmitUnsupportedErr(nonMatch) {
			t.Fatalf("must NOT retry without --wait-submit on %q", nonMatch)
		}
	}
}

func TestSendOrcaTerminalInputFallbackOnPromptDeliveryUnavailable(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "invocations.log")
	var exePath string
	if runtime.GOOS == "windows" {
		exePath = filepath.Join(dir, "orca-stub.cmd")
		script := "@echo off\r\n" +
			"setlocal enabledelayedexpansion\r\n" +
			"echo %*>>\"" + logFile + "\"\r\n" +
			"echo %* | findstr /C:\"terminal read\" >nul\r\n" +
			"if %errorlevel%==0 (\r\n" +
			"  echo {\"ok\":true,\"result\":{\"terminal\":{\"tail\":[\"ok\"]}}}\r\n" +
			"  exit /b 0\r\n" +
			")\r\n" +
			"echo %* | findstr /C:\"--wait-submit\" >nul\r\n" +
			"if %errorlevel%==0 (\r\n" +
			"  echo {\"id\":\"local\",\"ok\":false,\"error\":{\"code\":\"runtime_unavailable\",\"message\":\"Orca could not verify prompt-delivery support, so no input was sent\"}}\r\n" +
			"  exit /b 1\r\n" +
			")\r\n" +
			"echo {\"id\":\"local\",\"ok\":true,\"result\":{\"send\":{\"accepted\":true,\"prompt\":{\"provider\":\"old-host\",\"observation\":\"unsupported\"}}}}\r\n" +
			"exit /b 0\r\n"
		if err := os.WriteFile(exePath, []byte(script), 0o755); err != nil {
			t.Fatalf("write windows stub: %v", err)
		}
	} else {
		exePath = filepath.Join(dir, "orca-stub.sh")
		script := "#!/bin/sh\n" +
			"printf '%s\\n' \"$*\" >> \"" + logFile + "\"\n" +
			"case \"$*\" in\n" +
			"  *\"terminal read\"*) printf '%s\\n' '{\"ok\":true,\"result\":{\"terminal\":{\"tail\":[\"ok\"]}}}'; exit 0 ;;\n" +
			"  *\"--wait-submit\"*) printf '%s\\n' '{\"id\":\"local\",\"ok\":false,\"error\":{\"code\":\"runtime_unavailable\",\"message\":\"Orca could not verify prompt-delivery support, so no input was sent\"}}'; exit 1 ;;\n" +
			"  *) printf '%s\\n' '{\"id\":\"local\",\"ok\":true,\"result\":{\"send\":{\"accepted\":true,\"prompt\":{\"provider\":\"old-host\",\"observation\":\"unsupported\"}}}}'; exit 0 ;;\n" +
			"esac\n"
		if err := os.WriteFile(exePath, []byte(script), 0o755); err != nil {
			t.Fatalf("write unix stub: %v", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := sendOrcaTerminalInputWithOpts(ctx, exePath, "term_old_host_1", "继续整理方案", true, false, false, false, false, "antigravity"); err != nil {
		t.Fatalf("expected fallback without --wait-submit to succeed, got err: %v", err)
	}
	if _, permanentlyDisabled := orcaNoWaitSubmitExes.Load(exePath); permanentlyDisabled {
		t.Fatalf("runtime_unavailable prompt-delivery refusal must NOT permanently disable --wait-submit for %s", exePath)
	}
	rawLog, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read stub log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(rawLog)), "\n")
	var sendLines []string
	for _, ln := range lines {
		if strings.Contains(ln, "terminal send") {
			sendLines = append(sendLines, strings.TrimSpace(ln))
		}
	}
	if len(sendLines) != 2 {
		t.Fatalf("expected exactly 2 terminal send calls (with then without --wait-submit), got %d:\n%s", len(sendLines), string(rawLog))
	}
	if !strings.Contains(sendLines[0], "--wait-submit") {
		t.Fatalf("first call should include --wait-submit, got: %s", sendLines[0])
	}
	if strings.Contains(sendLines[1], "--wait-submit") || !strings.Contains(sendLines[1], "--enter") {
		t.Fatalf("second call should omit --wait-submit and keep --enter, got: %s", sendLines[1])
	}
}

func TestExtractAndStripOrcaExitedResumeNotice(t *testing.T) {
	// 1. Real captured Antigravity CLI `/exit` output (with trailing Windows shell prompt)
	agyLines := []string{
		"> 你好",
		"已完成处理。",
		"Resume with -c (or command below):",
		"agy --conversation=40a15319-e1eb-44ad-8748-a84aa42ac5a2",
		"",
		`D:\mywork>`,
	}
	cmd, exited := extractOrcaExitedResumeCommand(agyLines)
	if !exited || cmd != "agy --conversation=40a15319-e1eb-44ad-8748-a84aa42ac5a2" {
		t.Fatalf("expected agy exit cmd extracted, got exited=%v cmd=%q", exited, cmd)
	}
	stripped := strings.Join(stripOrcaExitedResumeNoticeLines(agyLines), "\n")
	if strings.Contains(stripped, "Resume with") || strings.Contains(stripped, "--conversation=") || strings.Contains(stripped, `D:\mywork>`) {
		t.Fatalf("expected exit notice and shell prompt stripped, got:\n%s", stripped)
	}
	if !strings.Contains(stripped, "已完成处理。") {
		t.Fatalf("expected real assistant output preserved, got:\n%s", stripped)
	}
	// CleanOrcaStartupPreamble must also strip persisted exit notices cleanly
	cleaned := CleanOrcaStartupPreamble(strings.Join(agyLines, "\n"))
	if strings.Contains(cleaned, "Resume with") || strings.Contains(cleaned, "40a15319-e1eb-44ad-8748-a84aa42ac5a2") {
		t.Fatalf("CleanOrcaStartupPreamble leaked exit notice:\n%s", cleaned)
	}

	// 1b. Real oh-my-posh Powerline shell prompt after agy `/exit` (`user@HOST  D:\mywork  [07:12]` + `❯`)
	ompLines := []string{
		"> 请只回复 OK",
		"OK",
		"Resume with -c (or command below):",
		"agy --conversation=ffba4486-4562-4cfa-93a7-083425574922",
		"27083@FENGZX \ue0b0 D:\\mywork \ue0b0                 [07:12]",
		"❯",
	}
	if ompCmd, ompExited := extractOrcaExitedResumeCommand(ompLines); !ompExited || ompCmd != "agy --conversation=ffba4486-4562-4cfa-93a7-083425574922" {
		t.Fatalf("expected oh-my-posh exit detected, got exited=%v cmd=%q", ompExited, ompCmd)
	}
	if ompStripped := strings.Join(stripOrcaExitedResumeNoticeLines(ompLines), "\n"); strings.Contains(ompStripped, "Resume with") || strings.Contains(ompStripped, "FENGZX") || !strings.Contains(ompStripped, "OK") {
		t.Fatalf("expected oh-my-posh exit prompt stripped cleanly, got:\n%s", ompStripped)
	}

	// 2. Claude Code & Codex CLI exit notices
	claudeLines := []string{"任务已完成。", "Resume this session with:", "claude --resume 11111111-2222-3333-4444-555555555555", `PS D:\mywork>`}
	if cCmd, cExited := extractOrcaExitedResumeCommand(claudeLines); !cExited || !strings.Contains(cCmd, "claude --resume 11111111-2222-3333-4444-555555555555") {
		t.Fatalf("expected claude exit detected, got exited=%v cmd=%q", cExited, cCmd)
	}
	codexLines := []string{"Done.", "To continue this session, run", "codex resume 99999999-8888-7777-6666-555555555555"}
	if xCmd, xExited := extractOrcaExitedResumeCommand(codexLines); !xExited || !strings.Contains(xCmd, "codex resume 99999999-8888-7777-6666-555555555555") {
		t.Fatalf("expected codex exit detected, got exited=%v cmd=%q", xExited, xCmd)
	}

	// 3. Negative guard: when an active TUI dock is present (e.g., assistant quoting resume commands in prose),
	// MUST NOT false-trigger exit detection!
	activeLines := []string{
		"你可以使用以下命令恢复会话：",
		"Resume with -c (or command below):",
		"agy --conversation=40a15319-e1eb-44ad-8748-a84aa42ac5a2",
		strings.Repeat("─", 40),
		">",
		strings.Repeat("─", 40),
		"? for shortcuts   auto · Gemini 4 Neon · high",
	}
	if _, falseExit := extractOrcaExitedResumeCommand(activeLines); falseExit {
		t.Fatalf("active TUI dock quoting resume command must NOT trigger exit detection")
	}
}

func TestParseOrcaTerminalSendRespAndMidTurnQueuedScreen(t *testing.T) {
	// Real Orca JSON receipt when sending a consecutive message while `agy` is already working
	rawJSON := []byte(`{
	  "ok": true,
	  "result": {
	    "send": {
	      "accepted": true,
	      "prompt": {
	        "provider": "antigravity",
	        "observation": "input_accepted",
	        "stages": ["input_accepted"],
	        "baselineExplicitWorkingStartedAt": 1796856988195,
	        "submit": {
	          "pastedAt": 1796856990400,
	          "enteredAt": 1796856990517
	        }
	      }
	    }
	  }
	}`)
	r := parseOrcaTerminalSendResp(rawJSON)
	if r.explicitFail || !r.accepted || !r.hasPromptReceipt || !r.baselineWorking || r.enteredAt != 1796856990517 {
		t.Fatalf("unexpected mid-turn receipt parse: %+v", r)
	}

	// Real `agy` mid-turn queued screen captured during 5-message burst test
	rule := strings.Repeat("─", 60)
	queuedTail := []string{
		"> 请运行 dir D:\\mywork\\starhelm\\internal 命令并简要汇报",
		"● Ran (dir D:\\mywork\\starhelm\\internal) (ctrl+o to expand)",
		"⣟  Running command... 1s",
		"▸ 短消息2",
		"▸ 短消息3：第二行...",
		"▸ 短消息4",
		"▸ 最后一条5：请把前面所有数字2/3/4/5一起回复确认 (alt+m to send immediately)",
		rule,
		">",
		rule,
		"  Press up to edit queued messages      auto · Gemini 4 Neon · high",
	}
	if !orcaScreenHasQueuedMessages(queuedTail) {
		t.Fatal("expected orcaScreenHasQueuedMessages=true for real queued screen")
	}
	if !orcaScreenShowsActiveWork(queuedTail) {
		t.Fatal("expected orcaScreenShowsActiveWork=true for real queued screen")
	}
	if !orcaScreenShowsSubmittedOrWorking(queuedTail, "短消息2") {
		t.Fatal("expected orcaScreenShowsSubmittedOrWorking=true for queued short message")
	}
	// Even if spinner momentarily disappears between ticks, queued line alone must still confirm submission!
	noSpinnerTail := []string{
		"▸ 短消息2",
		"▸ 最后一条5：请把前面所有数字2/3/4/5一起回复确认 (alt+m to send immediately)",
		rule,
		">",
		rule,
		"  Press up to edit queued messages      auto · Gemini 4 Neon · high",
	}
	if !orcaScreenShowsSubmittedOrWorking(noSpinnerTail, "短消息2") {
		t.Fatal("expected orcaScreenShowsSubmittedOrWorking=true for queued prompt even without spinner")
	}
}

func TestOrcaScreenShowsLiveExecution(t *testing.T) {
	rule := strings.Repeat("─", 60)

	// 1. Exact reproduction of user screenshot: `○ Running (...)` + `⣿ Running command...` + `esc to cancel`
	// while `orca agent list` reported a stale `"done"`.
	runningScreen := strings.Join([]string{
		"● Called 3 tool(s) (edit_file×2, read_file, run_command)",
		"○ Thought for 19.0s",
		"● Edited 2 files (oona-云服务CDN接入与分步覆盖-评估方案.md)",
		"○ Running (@' import hashlib, pathlib ... (ctrl+o to expand)",
		"⣿ Running command...",
		rule,
		">",
		rule,
		"esc to cancel                               auto · Gemini 4 Neon · high",
	}, "\n")
	if !OrcaScreenShowsLiveExecution(runningScreen) {
		t.Fatal("expected OrcaScreenShowsLiveExecution=true when screen shows Running command... and esc to cancel")
	}

	// 2. Hollow `○ Running (...)` alone (even between spinner redraw ticks) without idle `? for shortcuts`
	hollowOnly := strings.Join([]string{
		"● Edited 2 files (a.md)",
		"○ Running ([Console]::OutputEncoding = ...)",
		rule,
		">",
		rule,
		"auto · Gemini 4 Neon · high",
	}, "\n")
	if !OrcaScreenShowsLiveExecution(hollowOnly) {
		t.Fatal("expected OrcaScreenShowsLiveExecution=true for active hollow Running line without idle shortcuts hint")
	}

	// 3. Genuinely finished/idle turn with historical completed milestones MUST return false!
	idleScreen := strings.Join([]string{
		"● Called 4 tool(s) (edit_file×2, read_file, run_command)",
		"● Edited 2 files (oona-云服务CDN接入与分步覆盖-评估方案.md)",
		"● Ran (python -c ...)",
		"○ Thought for 19.0s",
		"已按要求完成更新并同步至笔记库（两侧 SHA-256 校验一致）。",
		rule,
		">",
		rule,
		"? for shortcuts                             auto · Gemini 4 Neon · high",
	}, "\n")
	if OrcaScreenShowsLiveExecution(idleScreen) {
		t.Fatal("expected OrcaScreenShowsLiveExecution=false for genuinely finished idle screen")
	}

	// 4. Exact regression from live `term_4af56f09`: a 34-line idle viewport that contains an earlier
	// canceled hollow tool call (`○ Editing 1 file ...` -> `⚠ agent executor error ... CORTEX_STEP_STATUS_CANCELED`),
	// followed by a later completed `> 继续` turn and live `? for shortcuts` footer.
	// formatOrcaScreen MUST preserve the live `? for shortcuts` footer, and OrcaScreenShowsLiveExecution
	// MUST return false both with and without `? for shortcuts`.
	liveIdleWithEarlierCanceledHollow := []string{
		"  本次精简内容",
		"  1. 移除本期不申请的资源。",
		rule,
		"> 资源申请单，要求内容简明清晰自然",
		"○ Thought for 23.0s",
		"● Explored 1 file (oona-生产环境CDN资源申请单.md)",
		"● Edited 1 file (oona-生产环境CDN资源申请单.md)",
		"○ Editing 1 file (oona-生产环境CDN资源申请单.md) (ctrl+o to expand)",
		"⚠ Statusline Error",
		"⚠ agent executor error: expected pending tool step at index 288, got status CORTEX_STEP_STATUS_CANCELED",
		"Error ID: fcc3813e-4245-4d24-911c-91036f94353f-289",
		rule,
		"> 继续",
		"○ Thought for 9.9s",
		"● Ran (python sync)",
		"  已润色精简完毕并同步至笔记库（两侧 SHA-256 校验一致，共 63 行，无乱码）：",
		"  1. 去冗余与去重复列。",
		"  2. 表达更自然顺畅。",
		rule,
		">",
		rule,
		"? for shortcuts                             auto · Gemini 4 Neon · high",
		"\ue0b6 🤖 Gemini 4 Neon (High) \ue0b4",
	}
	formattedIdle := formatOrcaScreen(liveIdleWithEarlierCanceledHollow)
	if !strings.Contains(formattedIdle, "? for shortcuts") {
		t.Fatalf("formatOrcaScreen must preserve live bottom `? for shortcuts` footer on short viewports, got:\n%s", formattedIdle)
	}
	if OrcaScreenShowsLiveExecution(formattedIdle) {
		t.Fatalf("expected OrcaScreenShowsLiveExecution=false for idle screen with earlier canceled hollow tool call:\n%s", formattedIdle)
	}
	withoutShortcuts := make([]string, 0, len(liveIdleWithEarlierCanceledHollow))
	for _, ln := range liveIdleWithEarlierCanceledHollow {
		if !strings.Contains(ln, "? for shortcuts") {
			withoutShortcuts = append(withoutShortcuts, ln)
		}
	}
	if orcaScreenShowsLiveExecution(withoutShortcuts) {
		t.Fatalf("expected orcaScreenShowsLiveExecution=false even without `? for shortcuts` when earlier hollow tool was canceled and followed by a newer `> 继续` turn")
	}

	// 5. Regression: completed tool milestones like `● Checked 1 task (task-689)` or assistant prose
	// quoting `esc to cancel` / `1 background task` above the idle composer MUST NOT keep a finished turn
	// stuck in StatusRunning!
	completedWithCheckedTask := []string{
		"● Checked 1 task (task-689)",
		"● Edited 1 file (round-48.mjs)",
		"● Ran (ego-browser nodejs -e \"...\") (ctrl+o to expand)",
		"▸ Thought for 6s, 226 tokens",
		"  已完成 7bOrTBbsrN 的同步更新。",
		"  - Fixed stale esc to cancel and 1 background task matcher in docs",
		strings.Repeat("─", 80),
		">",
		strings.Repeat("─", 80),
		"? for shortcuts                               auto · Gemini Neon · high",
		"\ue0b6 🤖 Gemini Neon (High) \ue0b4                 \ue0b6 💾 553.3K/1.0M (52.8%) \ue0b4",
	}
	if orcaScreenShowsLiveExecution(completedWithCheckedTask) {
		t.Fatalf("expected orcaScreenShowsLiveExecution=false when `● Checked 1 task (task-689)` sits in completed main body above idle footer")
	}
	if lineShowsActiveBackgroundWork("● Checked 1 task (task-689)", "● checked 1 task (task-689)") {
		t.Fatalf("expected lineShowsActiveBackgroundWork=false for completed tool milestone `● Checked 1 task (task-689)`")
	}
}

func TestOrcaAltMImmediateSendDetection(t *testing.T) {
	// 1. Exact reproduction of user screenshot: `▸ 数据展示形式excel (alt+m to send immediately)`
	agyQueued := []string{
		"⣿ Calling MCP tool...",
		"▸ 数据展示形式excel (alt+m to send immediately)",
		strings.Repeat("─", 60),
		">",
		strings.Repeat("─", 60),
		"Press up to edit queued messages",
	}
	if !orcaScreenShowsAltMImmediateHint(agyQueued) {
		t.Fatal("expected orcaScreenShowsAltMImmediateHint=true for agy queued prompt")
	}
	if !orcaScreenHasAltMQueuedItem(agyQueued, "") {
		t.Fatal("expected orcaScreenHasAltMQueuedItem=true even when subAgent is empty if screen explicitly prints alt+m hint")
	}

	// 2. Non-Antigravity CLI (Claude Code / Codex) without `alt+m to send immediately` MUST return false
	// so StarHelm never sends `\x1bm` (where `\x1b` is Esc!) to Claude/Codex!
	claudeWorking := []string{
		"● Read(main.go)",
		"✶ Thinking…",
		strings.Repeat("─", 60),
		">",
		strings.Repeat("─", 60),
		"esc to interrupt",
	}
	if orcaScreenHasAltMQueuedItem(claudeWorking, "claude") {
		t.Fatal("must NOT trigger Alt+M flush on Claude Code screen")
	}
	if orcaScreenHasAltMQueuedItem(claudeWorking, "codex") {
		t.Fatal("must NOT trigger Alt+M flush on Codex screen")
	}

	// 3. Idle Antigravity screen with `? for shortcuts` MUST return false
	agyIdle := []string{
		"已完成分析。",
		strings.Repeat("─", 60),
		">",
		strings.Repeat("─", 60),
		"? for shortcuts                             auto · Gemini 4 Neon · high",
	}
	if orcaScreenHasAltMQueuedItem(agyIdle, "antigravity") {
		t.Fatal("must NOT trigger Alt+M flush on idle Antigravity screen")
	}
}
