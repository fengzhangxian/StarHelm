package agents

import (
	"context"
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
