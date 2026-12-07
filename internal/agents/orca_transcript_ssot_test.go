package agents

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestComposeOrcaTranscriptScreen_ZeroViewportDuplication(t *testing.T) {
	rule := strings.Repeat("─", 72)
	transcriptLines := []string{
		"> 可以，补上。",
		"● Called 1 tool(s) (send_message)",
		"",
		"正在把优化后的两张测试环境弹窗截图脱敏压缩，并补传到云效 WTFP-1483 和 WTFP-1484 的验收评论中，完成后马上同步结果。",
		"",
		"> 卡住了吗?",
		"● Called 17 tool(s) (manage_subagents×2, call_mcp_tool×5, read_file×3, +3)",
		"",
		"刚才复用的旧上传子代理因为历史上下文太大卡在了思考阶段，我已将其终止并核实云效两个工单均未产生重复上传或重复评论。",
		"现已将两张脱敏压缩图精简到约 16KB，并切到轻量极速通道一次性补传到 WTFP-1483 和 WTFP-1484，完成后立刻回报。",
	}

	// Simulate volatile VT100 viewport frame with 2-space indented duplicate prose,
	// stacked short prompt redraws, stacked `⋮ 2 more`, and live subagent footer.
	liveScreen := strings.Join([]string{
		"> 可以，补上。",
		"> 可以，补上。",
		"  刚才复用的旧上传子代理因为历史上下文太大卡在了思考阶段，我已将其终止并核实云效两个工单均未产生重复上传或重复评论。",
		"  现已将两张脱敏压缩图精简到约 16KB，并切到轻量极速通道一次性补传到 WTFP-1483 和 WTFP-1484，完成后立刻回报。",
		"● Agent(self: Fast Yunxiao Attachment Uploader) · Gemini 4 Hydrogen Generating · 25m7s",
		rule,
		">",
		rule,
		"esc to cancel   auto · Gemini 4 Neon · high",
	}, "\n")

	composed := ComposeOrcaTranscriptScreen(transcriptLines, liveScreen)

	if cnt := strings.Count(composed, "现已将两张脱敏压缩图精简到约 16KB"); cnt != 1 {
		t.Fatalf("expected prose sentence exactly once (zero 0-space/2-space duplicate), got %d:\n%s", cnt, composed)
	}
	if cnt := strings.Count(composed, "> 可以，补上。"); cnt != 1 {
		t.Fatalf("expected user prompt exactly once, got %d:\n%s", cnt, composed)
	}
	if !strings.Contains(composed, "● Agent(self: Fast Yunxiao Attachment Uploader)") {
		t.Fatalf("expected live subagent status preserved in bottom dock:\n%s", composed)
	}
	if !strings.Contains(composed, "esc to cancel") {
		t.Fatalf("expected bottom hint bar preserved in dock:\n%s", composed)
	}
}

func TestComposeOrcaTranscriptScreen_LiveQuestionAndSpinnerReplacement(t *testing.T) {
	rule := strings.Repeat("─", 72)
	transcriptLines := []string{
		"> 请排查 WTFP-1468",
		"● Called 3 tool(s) (read_file×3)",
		"",
		"已完成排查，请拍板方案：",
	}

	// Frame 1: Live trailing Question TUI block present -> kept as single-frame tail for UI intercept decision
	frame1 := strings.Join([]string{
		"  已完成排查，请拍板方案：",
		"Question",
		rule,
		"Question 2/3: WTFP-1468 (搜索支持搜索用户 ID): 希望按哪种匹配与生效范围实现?",
		"> 1. (Recommended) 方案 A: 仅改 community 搜用户+联想",
		"  2. 方案 B: 升级 ES 索引 mapping",
		"  3. Write-in...",
		"  ↑/↓ Navigate · ← Back · → Next · enter Select · esc Skip",
		rule,
		">",
		rule,
		"esc to cancel   auto · Gemini 4 Neon · high",
	}, "\n")
	c1 := ComposeOrcaTranscriptScreen(transcriptLines, frame1)
	if !strings.Contains(c1, "Question 2/3:") || !strings.Contains(c1, "方案 A") {
		t.Fatalf("expected live trailing Question block preserved on Frame 1:\n%s", c1)
	}
	if cnt := strings.Count(c1, "已完成排查，请拍板方案："); cnt != 1 {
		t.Fatalf("expected transcript prose not duplicated by viewport on Frame 1, got %d:\n%s", cnt, c1)
	}

	// Frame 2: Question answered; live Braille spinner + checklist with stacked `⋮ 2 more`
	frame2 := strings.Join([]string{
		"Question 2/3: WTFP-1468 (stale in scrollback)",
		"> 1. (Recommended) 方案 A",
		"  ↑/↓ Navigate · enter Submit All · esc Skip",
		"⠇ Analyzing search query mapping.... 4s",
		"⣿ 1/8 steps · Calling MCP tool... 1s",
		"  ⎿  ✓ Investigate root causes",
		"     ● Verify 1.2.0",
		"     ⋮ 2 more",
		"     ⋮ 2 more",
		"     ⋮ 2 more",
		rule,
		">",
		rule,
		"esc to cancel   auto · Gemini 4 Neon · high",
	}, "\n")
	c2 := ComposeOrcaTranscriptScreen(transcriptLines, frame2)
	if strings.Contains(c2, "Question 2/3:") {
		t.Fatalf("expected answered Question vanished completely on Frame 2:\n%s", c2)
	}
	if !strings.Contains(c2, "Analyzing search query mapping.... 4s") {
		t.Fatalf("expected live 4s spinner shown on Frame 2:\n%s", c2)
	}
	if cnt := strings.Count(c2, "⋮ 2 more"); cnt != 1 {
		t.Fatalf("expected '⋮ 2 more' deduplicated to 1 on Frame 2, got %d:\n%s", cnt, c2)
	}

	// Frame 3: Next second (7s) cleanly replaces 4s without accumulating!
	frame3 := strings.Join([]string{
		"⠸ Analyzing search query mapping.... 7s",
		rule,
		">",
		rule,
		"esc to cancel   auto · Gemini 4 Neon · high",
	}, "\n")
	c3 := ComposeOrcaTranscriptScreen(transcriptLines, frame3)
	if strings.Contains(c3, "4s") || !strings.Contains(c3, "7s") {
		t.Fatalf("expected 7s spinner to replace 4s cleanly:\n%s", c3)
	}
}

func TestResolveOrcaTranscriptScreen_StatCacheAndLiveGrowth(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	convUUID := "11111111-2222-3333-4444-555555555555"
	taskID := "tsk_ssot_live_test"
	ClearOrcaTranscriptCacheForKey(taskID)
	defer ClearOrcaTranscriptCacheForKey(taskID)

	logDir := filepath.Join(tmpHome, ".gemini", "antigravity-cli", "brain", convUUID, ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	logPath := filepath.Join(logDir, "transcript.jsonl")

	writeLines := func(entries []map[string]any) {
		var sb strings.Builder
		for _, e := range entries {
			b, _ := json.Marshal(e)
			sb.Write(b)
			sb.WriteByte('\n')
		}
		if err := os.WriteFile(logPath, []byte(sb.String()), 0o644); err != nil {
			t.Fatalf("write transcript: %v", err)
		}
	}

	turn1 := []map[string]any{
		{"type": "USER_INPUT", "content": "<USER_REQUEST>\n请读取 tasks/" + taskID + "/brief.md 并开始修复。\n</USER_REQUEST>"},
		{"type": "PLANNER_RESPONSE", "content": "", "tool_calls": []map[string]any{{"name": "read_file"}}},
		{"type": "PLANNER_RESPONSE", "content": "第一轮已完成排查，准备补传截图。"},
	}
	writeLines(turn1)

	resumeCmd := "agy --conversation " + convUUID
	rule := strings.Repeat("─", 72)
	live1 := strings.Join([]string{
		"  第一轮已完成排查，准备补传截图。",
		rule,
		">",
		rule,
		"esc to cancel   auto · Gemini 4 Neon · high",
	}, "\n")

	s1, ok1 := ResolveOrcaTranscriptScreen(context.Background(), "", "term_1", taskID, resumeCmd, live1)
	if !ok1 || s1 == "" {
		t.Fatalf("expected SSOT hit on Turn 1")
	}
	if cnt := strings.Count(s1, "第一轮已完成排查，准备补传截图。"); cnt != 1 {
		t.Fatalf("expected Turn 1 prose exactly once, got %d:\n%s", cnt, s1)
	}

	// Second call with unchanged file hits stat cache cleanly
	s1Cached, ok1b := ResolveOrcaTranscriptScreen(context.Background(), "", "term_1", taskID, resumeCmd, live1)
	if !ok1b || s1Cached != s1 {
		t.Fatalf("expected identical output from stat cache")
	}

	// Append Turn 2 to transcript.jsonl while live viewport is still scrolled up at Turn 1!
	time.Sleep(15 * time.Millisecond)
	turn2 := append(turn1,
		map[string]any{"type": "USER_INPUT", "content": "<USER_REQUEST>\n可以，补上。\n</USER_REQUEST>"},
		map[string]any{"type": "PLANNER_RESPONSE", "content": "现已将两张脱敏压缩图精简到约 16KB，一次性补传完成。"},
	)
	writeLines(turn2)

	s2, ok2 := ResolveOrcaTranscriptScreen(context.Background(), "", "term_1", taskID, resumeCmd, live1)
	if !ok2 || !strings.Contains(s2, "现已将两张脱敏压缩图精简到约 16KB") {
		t.Fatalf("expected SSOT to pick up newly flushed Turn 2 even while viewport stayed scrolled up:\n%s", s2)
	}
	if cnt := strings.Count(s2, "第一轮已完成排查，准备补传截图。"); cnt != 1 {
		t.Fatalf("expected Turn 1 still exactly once after Turn 2 growth, got %d:\n%s", cnt, s2)
	}
}

func TestIsOrcaTUIPickerScreen_ExcludesQuestionCheckpoints(t *testing.T) {
	rule := strings.Repeat("─", 72)
	questionScreen := strings.Join([]string{
		"Question",
		rule,
		"Question 2/3: WTFP-1468 (搜索支持搜索用户 ID): 希望按哪种匹配与生效范围实现?",
		"> 1. (Recommended) 方案 A",
		"  2. 方案 B",
		"  3. Write-in...",
		"  ↑/↓ Navigate · ← Back · → Next · enter Select · esc Skip",
	}, "\n")
	if isOrcaTUIPickerScreen(questionScreen) {
		t.Fatalf("Question checkpoint with 'enter Select · esc Skip' must NOT be misclassified as a slash-command TUI picker!")
	}

	mcpScreen := strings.Join([]string{
		"MCP Servers",
		"> ● magpie  Tools: 42",
		"  ● dbx  Tools: 16",
		"Keyboard: ↑/↓ navigate  Enter select  Esc go back",
	}, "\n")
	if !isOrcaTUIPickerScreen(mcpScreen) {
		t.Fatalf("MCP Servers slash-command picker must still be recognized as a TUI picker")
	}
}

func TestIncrementalTranscriptParser_ExactParityAndPartialLine(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "transcript.jsonl")

	p := newTranscriptIncrementalParser()
	appendRaw := func(s string) {
		f, err := os.OpenFile(fp, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			t.Fatalf("open append: %v", err)
		}
		defer f.Close()
		if _, err := f.WriteString(s); err != nil {
			t.Fatalf("write append: %v", err)
		}
	}

	// Step 1: User turn + first tool call + partial unterminated JSON line at EOF
	appendRaw(`{"type":"USER_INPUT","content":"<USER_REQUEST>\n检查订单超时接口\n</USER_REQUEST>"}` + "\n")
	appendRaw(`{"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"read_file"}]}` + "\n")
	appendRaw(`{"type":"PLANNER_RESPONSE","content":"","tool_calls":[{"name":"edit_fi`) // partial write!

	main1, hash1, _, _, ok1 := p.FeedFile(context.Background(), fp)
	if !ok1 || !strings.Contains(main1, "> 检查订单超时接口") || !strings.Contains(main1, "● Called 1 tool(s) (read_file)") {
		t.Fatalf("unexpected step 1 main:\n%s", main1)
	}
	if hash1 == "" {
		t.Fatalf("expected non-empty mainHash")
	}

	// Step 2: Finish partial line + append assistant prose -> tool count merges to 2 then flushes cleanly once!
	appendRaw(`le"}]}` + "\n")
	appendRaw(`{"type":"PLANNER_RESPONSE","content":"已完成订单超时接口排查与修复。"}` + "\n")

	main2, hash2, _, _, ok2 := p.FeedFile(context.Background(), fp)
	if !ok2 || hash2 == hash1 {
		t.Fatalf("expected updated mainHash after step 2")
	}
	if strings.Contains(main2, "Called 1 tool(s)") || strings.Count(main2, "Called 2 tool(s) (read_file, edit_file)") != 1 {
		t.Fatalf("expected single merged tool summary without duplicate Called 1:\n%s", main2)
	}

	// Byte-for-byte parity with a fresh full parse!
	freshLines := parseAgentTranscriptLines(context.Background(), fp)
	freshMain := preformatOrcaTranscriptMain(freshLines)
	if main2 != freshMain {
		t.Fatalf("incremental mainStr drifted from full parse!\n--- incremental ---\n%s\n--- full ---\n%s", main2, freshMain)
	}
}

func TestResolveOrcaTranscriptScreenParts_DockOnlySafety(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "transcript.jsonl")
	raw := `{"type":"USER_INPUT","content":"<USER_REQUEST>\n跑一下全量回归\n</USER_REQUEST>"}` + "\n" +
		`{"type":"PLANNER_RESPONSE","content":"正在执行测试。"}` + "\n"
	if err := os.WriteFile(fp, []byte(raw), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	key := "tsk_dock_safe_1"
	ClearOrcaTranscriptCacheForKey(key)
	defer ClearOrcaTranscriptCacheForKey(key)

	rule := strings.Repeat("─", 72)
	spinnerLive := strings.Join([]string{
		"⠇ Running tests.... 4s",
		rule,
		">",
		rule,
		"esc to cancel   auto · Gemini 4 Neon · high",
	}, "\n")
	full1, hash1, dock1, safe1, ok1 := ResolveOrcaTranscriptScreenByPathParts(context.Background(), key, fp, spinnerLive)
	if !ok1 || full1 == "" || hash1 == "" || !safe1 || !strings.Contains(dock1, "Running tests.... 4s") {
		t.Fatalf("expected dockOnlySafe=true for Braille spinner tick, got ok=%v safe=%v hash=%q dock=%q", ok1, safe1, hash1, dock1)
	}

	// Interactive Question TUI MUST disable dockOnlySafe so termBody renders/updates the question panel!
	qLive := strings.Join([]string{
		"Question",
		rule,
		"Question 1/1: 是否继续发布？",
		"> 1. (Recommended) 继续",
		"  2. 暂缓",
		"  ↑/↓ Navigate · enter Select · esc Skip",
	}, "\n")
	_, hash2, _, safe2, ok2 := ResolveOrcaTranscriptScreenByPathParts(context.Background(), key, fp, qLive)
	if !ok2 || hash2 != hash1 || safe2 {
		t.Fatalf("expected dockOnlySafe=false for Question TUI panel, got ok=%v safe=%v", ok2, safe2)
	}

	// Context-cancelled read must NEVER poison stat cache with emptyParsed or partial content!
	cancelKey := "tsk_cancel_no_poison"
	ClearOrcaTranscriptCacheForKey(cancelKey)
	defer ClearOrcaTranscriptCacheForKey(cancelKey)
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, _, _, ok := ResolveOrcaTranscriptScreenByPathParts(cancelCtx, cancelKey, fp, spinnerLive); ok {
		t.Fatalf("expected cancelled ctx call to return ok=false")
	}
	if fullAfter, _, _, _, okAfter := ResolveOrcaTranscriptScreenByPathParts(context.Background(), cancelKey, fp, spinnerLive); !okAfter || !strings.Contains(fullAfter, "正在执行测试。") {
		t.Fatalf("cancelled call poisoned stat cache! got ok=%v full=%q", okAfter, fullAfter)
	}

	// Codex response_item with string payload.content and function_call must parse without dropping lines!
	codexFP := filepath.Join(dir, "codex_rollout.jsonl")
	codexRaw := `{"type":"response_item","payload":{"type":"function_call","name":"run_command","content":{"cmd":"go test"}}}` + "\n" +
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":"Codex 字符串格式回复正常解析。"}}` + "\n"
	if err := os.WriteFile(codexFP, []byte(codexRaw), 0o644); err != nil {
		t.Fatalf("write codex: %v", err)
	}
	cLines := parseAgentTranscriptLines(context.Background(), codexFP)
	cJoined := strings.Join(cLines, "\n")
	if !strings.Contains(cJoined, "Called 1 tool(s) (run_command)") || !strings.Contains(cJoined, "Codex 字符串格式回复正常解析。") {
		t.Fatalf("expected Codex non-array payload.content to parse cleanly:\n%s", cJoined)
	}
}

func BenchmarkIncrementalTranscriptAppendVsFull(b *testing.B) {
	dir := b.TempDir()
	fp := filepath.Join(dir, "big_transcript.jsonl")
	var sb strings.Builder
	// Generate a realistic ~2.5MB JSONL transcript (~120 turns + large TOOL_RESULT payloads)
	toolBlob := strings.Repeat("func processOrder(ctx context.Context, id string) error { return nil } // line payload\n", 140)
	for i := 0; i < 120; i++ {
		u, _ := json.Marshal(map[string]any{"type": "USER_INPUT", "content": "<USER_REQUEST>\n第 " + string(rune('A'+i%26)) + " 轮排查任务\n</USER_REQUEST>"})
		sb.Write(u)
		sb.WriteByte('\n')
		tr, _ := json.Marshal(map[string]any{"type": "TOOL_RESULT", "content": toolBlob})
		sb.Write(tr)
		sb.WriteByte('\n')
		p, _ := json.Marshal(map[string]any{"type": "PLANNER_RESPONSE", "content": "已完成本轮排查并验证无异常，相关模块运行稳定。", "tool_calls": []map[string]any{{"name": "read_file"}, {"name": "edit_file"}}})
		sb.Write(p)
		sb.WriteByte('\n')
	}
	baseBytes := []byte(sb.String())
	if err := os.WriteFile(fp, baseBytes, 0o644); err != nil {
		b.Fatalf("write big transcript: %v", err)
	}
	deltaLine := []byte(`{"type":"PLANNER_RESPONSE","content":"新增单条增量回复：所有单测通过。"}` + "\n")

	b.Run("LegacyFullMapReparse_2.5MB", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			f, err := os.Open(fp)
			if err != nil {
				b.Fatal(err)
			}
			var count int
			readLinesBoundedWhile(f, 4*1024*1024, func(rawLine string) bool {
				var ev map[string]any
				if json.Unmarshal([]byte(rawLine), &ev) == nil {
					if ev["type"] == "PLANNER_RESPONSE" {
						count++
					}
				}
				return true
			})
			_ = f.Close()
			if count == 0 {
				b.Fatal("empty")
			}
		}
	})

	b.Run("OptimizedFullParse_2.5MB", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			lines := parseAgentTranscriptLines(context.Background(), fp)
			_ = preformatOrcaTranscriptMain(lines)
		}
	})

	b.Run("IncrementalDeltaParse_InMemory", func(b *testing.B) {
		parser := newTranscriptIncrementalParser()
		if _, _, _, _, ok := parser.FeedFile(context.Background(), fp); !ok {
			b.Fatalf("cold feed failed")
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			parser.feedDeltaBytes(context.Background(), deltaLine, false)
			parser.rebuildFormattedMain()
		}
	})

	b.Run("StatCacheHit_DockOnly", func(b *testing.B) {
		key := "bench_stat_hit"
		ClearOrcaTranscriptCacheForKey(key)
		defer ClearOrcaTranscriptCacheForKey(key)
		live := "⠇ Streaming step 4.... 4s\n" + strings.Repeat("─", 72) + "\n>\n" + strings.Repeat("─", 72) + "\nesc to cancel   auto · Claude Sonnet"
		_, _, _, _, ok := ResolveOrcaTranscriptScreenByPathParts(context.Background(), key, fp, live)
		if !ok {
			b.Fatal("cold cache fill failed")
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			_, _, _, _, _ = ResolveOrcaTranscriptScreenByPathParts(context.Background(), key, fp, live)
		}
	})
}

