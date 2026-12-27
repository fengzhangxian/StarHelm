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

func TestComposeOrcaTranscriptScreen_PreservesUnflushedLiveTurn(t *testing.T) {
	rule := strings.Repeat("─", 72)
	mainLines := []string{
		"> 请帮我梳理本周重点工作",
		"如果你认可这个方向，接下来需要我帮你做哪一步？",
	}
	mainStr := preformatOrcaTranscriptMain(mainLines)

	// Live screen shows Turn 2 prompt + reply BEFORE JSONL flushes Turn 2!
	liveScreen := strings.Join([]string{
		"> 先帮我输出一份云侧未来工作安排清单文档",
		"● Edited 1 file (oona-云侧未来工作安排清单.md)",
		"  已输出《OONA 云侧未来工作安排清单》并同步至笔记镜像目录（两侧 SHA-256 一致，UTF-8 编码校验通过）。",
		rule,
		">",
		rule,
		"? for shortcuts   auto · gemini-4-neon-high · high",
	}, "\n")

	full, _, safe := composePreformattedTranscriptWithLiveDockParts(mainStr, liveScreen)
	if safe {
		t.Fatalf("expected dockOnlySafe=false when liveScreen has unflushed Turn 2 body")
	}
	if !strings.Contains(full, "先帮我输出一份云侧未来工作安排清单文档") || !strings.Contains(full, "已输出《OONA 云侧未来工作安排清单》") {
		t.Fatalf("expected unflushed Turn 2 prompt & reply preserved in composed screen:\n%s", full)
	}

	// Once JSONL flushes Turn 2 into mainStr, duplication must be ZERO and dockOnlySafe returns true!
	flushedMain := preformatOrcaTranscriptMain(append(mainLines,
		"",
		"> 先帮我输出一份云侧未来工作安排清单文档",
		"● Edited 1 file (oona-云侧未来工作安排清单.md)",
		"已输出《OONA 云侧未来工作安排清单》并同步至笔记镜像目录（两侧 SHA-256 一致，UTF-8 编码校验通过）。",
	))
	full2, _, safe2 := composePreformattedTranscriptWithLiveDockParts(flushedMain, liveScreen)
	if !safe2 {
		t.Fatalf("expected dockOnlySafe=true once Turn 2 is flushed into mainStr:\n%s", full2)
	}
	if cnt := strings.Count(full2, "已输出《OONA 云侧未来工作安排清单》"); cnt != 1 {
		t.Fatalf("expected zero duplication after JSONL flush, got %d:\n%s", cnt, full2)
	}
}

func TestResolveOrcaTranscriptScreen_AutoHealsStaleUUIDAndFastLanePeek(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	taskID := "batch_120b67f9"
	ClearOrcaTranscriptCacheForKey(taskID)
	defer ClearOrcaTranscriptCacheForKey(taskID)

	oldUUID := "d0dd4fae-7544-4f04-9585-85e7e9fb0f20"
	newUUID := "5e3b688e-9b31-4536-b711-6ad0fbb5a93e"
	mkLog := func(uid string, entries []map[string]any, modAge time.Duration) string {
		dir := filepath.Join(tmpHome, ".gemini", "antigravity-cli", "brain", uid, ".system_generated", "logs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		fp := filepath.Join(dir, "transcript_full.jsonl")
		var sb strings.Builder
		for _, e := range entries {
			b, _ := json.Marshal(e)
			sb.Write(b)
			sb.WriteByte('\n')
		}
		if err := os.WriteFile(fp, []byte(sb.String()), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
		ts := time.Now().Add(-modAge)
		_ = os.Chtimes(fp, ts, ts)
		return fp
	}

	turn1 := []map[string]any{
		{"type": "USER_INPUT", "content": "<USER_REQUEST>\n任务：tasks/" + taskID + "/attachments/starhelm-prompt.md\n</USER_REQUEST>"},
		{"type": "PLANNER_RESPONSE", "content": "如果你认可这个方向，接下来需要我帮你做哪一步？"},
	}
	mkLog(oldUUID, turn1, 72*time.Hour)
	newPath := mkLog(newUUID, append(append([]map[string]any(nil), turn1...),
		map[string]any{"type": "USER_INPUT", "content": "<USER_REQUEST>\n先帮我输出一份云侧未来工作安排清单文档\n</USER_REQUEST>"},
		map[string]any{"type": "PLANNER_RESPONSE", "content": "已输出《OONA 云侧未来工作安排清单》并同步至笔记镜像目录（两侧 SHA-256 一致，UTF-8 编码校验通过）。"},
	), 1*time.Second)

	rule := strings.Repeat("─", 72)
	liveScreen := strings.Join([]string{
		"● Edited 1 file (oona-云侧未来工作安排清单.md)",
		"  已输出《OONA 云侧未来工作安排清单》并同步至笔记镜像目录（两侧 SHA-256 一致，UTF-8 编码校验通过）。",
		rule,
		">",
		rule,
		"? for shortcuts   auto · gemini-4-neon-high · high",
	}, "\n")

	// Even when resumeCmd still points to the stale 3-day-old UUID, ResolveOrcaTranscriptScreenParts must
	// automatically lock onto the fresher live conversation UUID containing both Turn 1 and Turn 2!
	staleResumeCmd := `agy --conversation "` + oldUUID + `"`
	full, hash1, _, _, ok := ResolveOrcaTranscriptScreenParts(context.Background(), "", "term_test", taskID, staleResumeCmd, liveScreen)
	if !ok || !strings.Contains(full, "先帮我输出一份云侧未来工作安排清单文档") || !strings.Contains(full, "已输出《OONA 云侧未来工作安排清单》") {
		t.Fatalf("expected auto-heal from stale UUID to live UUID, got ok=%v full:\n%s", ok, full)
	}

	// Now append Turn 3 directly to newPath -> PeekCachedOrcaTranscriptDelta must detect it in <1ms with ZERO subprocesses!
	time.Sleep(15 * time.Millisecond)
	f, err := os.OpenFile(newPath, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatalf("open append: %v", err)
	}
	_, _ = f.WriteString(`{"type":"PLANNER_RESPONSE","content":"第三轮新增回复：已补充钉钉同步稿。"}` + "\n")
	_ = f.Close()

	full3, hash3, _, _, changed := PeekCachedOrcaTranscriptDelta(context.Background(), taskID, "term_test", staleResumeCmd, liveScreen)
	if !changed || hash3 == hash1 || !strings.Contains(full3, "第三轮新增回复：已补充钉钉同步稿。") {
		t.Fatalf("expected PeekCachedOrcaTranscriptDelta to catch Turn 3 immediately, got changed=%v hash3=%q full3:\n%s", changed, hash3, full3)
	}
}

func TestOrcaTranscriptDedupWrappedBoxDrawingTableWithInlineCode(t *testing.T) {
	mainStr := strings.Join([]string{
		"> 有这么多要确认的吗？你确认下",
		"",
		"真正需要你点头的其实只有 2 件事：",
		"",
		"| 序号 | 需要你确认的事 | 为什么需要你点头 | 你同意后我直接做 |",
		"| :---: | :--- | :--- | :--- |",
		"| 1 | **是否授权我进入开发并发布测试环境** | 前面只要求“分析”，未授权改代码、合 `main`、部署测试和在云效发评论 | 按现有平台协议风格新增贴纸批量读取接口（兼容历史 DB 贴纸自动转存 S3），验证合入 `main`、发测试环境，并在云效 `WTFP-1537` 回复 `@陈念鹏` 对齐契约 |",
		"| 2 | **本地 `WTFP-1509` 未提交改动是否由我一并收口**（`D:/work/_worktrees/repo-wtfp1509`） | 属于另一工作区的未提交改动，不能未经确认替你提交合并 | 跑通编译与单测后提交推送、建 MR 合入 `main` 并部署测试环境验收；暂不处理就保持原样不动 |",
		"",
		"两项都同意回个“都同意”就行，我立刻开工；只想做其中一项告诉我编号即可。",
	}, "\n")

	rule := strings.Repeat("─", 72)
	liveScreen := strings.Join([]string{
		"┌────┬──────────────────────────────────────┬───────────────────────────────────┬────────────────────────────────────────────────────────┐",
		"│ 1  │ 是否授权我进入开发并发布测试环境     │ 前面只要求“分析”，未授权改代码、合│ 按现有平台协议风格新增贴纸批量读取接口（兼容历史 DB 贴纸 │",
		"│    │                                      │ main、部署测试和在云效发评论      │ 自动转存 S3），验证合入 main、发测试环境，并在云效       │",
		"│    │                                      │                                   │ WTFP-1537 回复 @陈念鹏 对齐契约                          │",
		"├────┼──────────────────────────────────────┼───────────────────────────────────┼────────────────────────────────────────────────────────┤",
		"│ 2  │ 本地 WTFP-1509 未提交改动是否由我一并│ 属于另一工作区的未提交改动，不能未│ 跑通编译与单测后提交推送、建 MR 合入 main 并部署测试环境 │",
		"│    │ 收口（D:/work/_worktrees/repo-wtfp1509）│ 经确认替你提交合并                │ 验收；暂不处理就保持原样不动                             │",
		"└────┴──────────────────────────────────────┴───────────────────────────────────┴────────────────────────────────────────────────────────┘",
		"  两项都同意回个“都同意”就行，我立刻开工；只想做其中一项告诉我编号即可。",
		rule,
		">",
		rule,
		"? for shortcuts   auto · gemini-4-neon-high · high",
	}, "\n")

	// 1. Transcript SSOT composition must NOT append a duplicate box-drawing table or duplicate footer sentence!
	full, _, dockOnlySafe, diverged := composePreformattedTranscriptWithLiveDockPartsEx(mainStr, liveScreen)
	if diverged || !dockOnlySafe {
		t.Fatalf("expected dockOnlySafe=true diverged=false when PTY only mirrors committed table, got safe=%v diverged=%v", dockOnlySafe, diverged)
	}
	if got := strings.Count(full, "两项都同意回个"); got != 1 {
		t.Fatalf("expected trailing sentence once (no duplicate table/footer), got %d occurrences:\n%s", got, full)
	}
	if strings.Contains(full, "│ 1") {
		t.Fatalf("expected zero duplicated PTY box-drawing table rows, got:\n%s", full)
	}

	// 2. MergeOrcaScreenHistory (alignNormalizedTranscriptAndLiveMain) must ALSO deduplicate cleanly!
	merged := MergeOrcaScreenHistory(mainStr+"\n"+rule+"\n>\n"+rule, liveScreen)
	if got := strings.Count(merged, "两项都同意回个"); got != 1 {
		t.Fatalf("MergeOrcaScreenHistory duplicated table/footer (%d occurrences):\n%s", got, merged)
	}
	if strings.Contains(merged, "│ 1") {
		t.Fatalf("MergeOrcaScreenHistory leaked duplicated PTY box-drawing table rows:\n%s", merged)
	}

	// 3. A genuinely NEW user reply / streamed line after the table MUST still be preserved!
	liveWithNew := strings.Replace(liveScreen, "\n"+rule+"\n>", "\n> 都同意\n● Starting implementation on new batch sticker endpoint...\n"+rule+"\n>", 1)
	full2, _, _, _ := composePreformattedTranscriptWithLiveDockPartsEx(mainStr, liveWithNew)
	if !strings.Contains(full2, "> 都同意") || strings.Contains(full2, "│ 1") {
		t.Fatalf("expected new turn preserved without duplicating prior table, got:\n%s", full2)
	}
}

func TestOrcaTranscriptSSOTPreservesShortQueuedFollowUpsAndStripsExitNotice(t *testing.T) {
	mainStr := preformatOrcaTranscriptMain([]string{
		"> 请运行 dir 命令并简要汇报",
		"● Ran (dir)",
	})
	rule := strings.Repeat("─", 60)
	liveQueued := strings.Join([]string{
		"> 请运行 dir 命令并简要汇报",
		"● Ran (dir)",
		"⣟  Running command... 1s",
		"▸ 短消息2",
		"▸ 短消息3：第二行...",
		"▸ 短消息4",
		"▸ 最后一条5 (alt+m to send immediately)",
		rule,
		">",
		rule,
		"  Press up to edit queued messages      auto · Gemini 4 Neon · high",
	}, "\n")

	full, _, safe := composePreformattedTranscriptWithLiveDockParts(mainStr, liveQueued)
	if safe {
		t.Fatalf("expected dockOnlySafe=false when liveQueued has unflushed queued prompts")
	}
	for _, want := range []string{"▸ 短消息2", "▸ 短消息3", "▸ 短消息4", "▸ 最后一条5"} {
		if !strings.Contains(full, want) {
			t.Fatalf("expected queued follow-up %q preserved in SSOT composed screen:\n%s", want, full)
		}
	}

	// Exit notice must be stripped cleanly from composed SSOT screen too
	liveExited := strings.Join([]string{
		"> 请运行 dir 命令并简要汇报",
		"● Ran (dir)",
		"Resume with -c (or command below):",
		"agy --conversation=40a15319-e1eb-44ad-8748-a84aa42ac5a2",
		`D:\mywork>`,
	}, "\n")
	fullExited, _, _ := composePreformattedTranscriptWithLiveDockParts(mainStr, liveExited)
	if strings.Contains(fullExited, "Resume with") || strings.Contains(fullExited, "40a15319-e1eb-44ad-8748-a84aa42ac5a2") {
		t.Fatalf("expected exit notice stripped from composed SSOT screen:\n%s", fullExited)
	}
}

func TestClaudeCodeInlineCopyReplyAndCustomStatusBarStripped(t *testing.T) {
	mainStr := preformatOrcaTranscriptMain([]string{
		"> 请新增 Mul 函数并补单测",
		"已完成。",
	})
	live := strings.Join([]string{
		"> 请新增 Mul 函数并补单测",
		"已完成。",
		"                                                        [ ⧉ copy reply ]",
		"✻ Sautéed for 22s · 12:04",
		"",
		">\u00a0",
		"  Model:\u00a0智能路由\u00a0·\u00a0routing\u00a0group\u00a0|\u00a0Ctx:\u00a00\u00a0|\u00a0⎇\u00a0starhelm/loc_b6307ad4-1213-120422\u00a0|\u00a0(+11,-0)",
		"  ⏵⏵ bypass permissions on (shift+tab to cycle)",
	}, "\n")

	curMain, curFooter := splitOrcaScreenFooter(strings.Split(live, "\n"))
	joinedMain := strings.Join(curMain, "\n")
	if strings.Contains(joinedMain, "Model:") || strings.Contains(joinedMain, "bypass permissions") {
		t.Fatalf("expected Claude status bar & mode row peeled into footer, got main:\n%s", joinedMain)
	}
	if strings.HasSuffix(strings.TrimSpace(joinedMain), ">") {
		t.Fatalf("expected bare trailing idle prompt peeled from main, got:\n%s", joinedMain)
	}
	if len(curFooter) < 2 {
		t.Fatalf("expected footer to hold status bar & mode row, got: %#v", curFooter)
	}

	full, dock, _ := composePreformattedTranscriptWithLiveDockParts(mainStr, live)
	if strings.Contains(full, "copy reply") {
		t.Fatalf("expected [ ⧉ copy reply ] stripped from composed screen:\n%s", full)
	}
	if strings.Contains(dock, "copy reply") {
		t.Fatalf("expected [ ⧉ copy reply ] stripped from dock:\n%s", dock)
	}
	if isOrcaFooterOrChrome("| --- | --- |") {
		t.Fatalf("Markdown table separator row must NOT be misclassified as footer chrome")
	}
}

func TestClaudeCodeBootSplashPastedBoxAndCollapsedToolStripped(t *testing.T) {
	mainStr := preformatOrcaTranscriptMain([]string{
		"> [QA-W2] 订单导出接口 504 慢 SQL 排查与分页改造",
		"● Called 2 tool(s) (Bash, mcp__magpie__magpie-memory__memory_search)",
	})
	live := strings.Join([]string{
		"▐▛███▛█   Claude Code v2.1.346",
		"▝▜██████▀  智能路由 · routing group with medium effort · API Usage Billing",
		` ▝▝   ▝▝   ~\AppData\Local\StarHelm\Data\tasks\loc_4f5bb1f4\workspace`,
		"",
		"╭─────────────────────────────────────╮",
		"│ 13:01 ╔═══════════════════════════╗ │",
		"│       ║ [ pasted text · 5 lines ] ║ │",
		"│       ╚═══════════════════════════╝ │",
		"╰─────────────────────────────────────╯",
		"                                                Ran 13 commands, used 1 magpie magpie-memory__memory_search, used 2 T… ●",
		"",
		"✽ Flowing… (1m 26s · ↓ 4.1k tokens · thinking with medium effort)",
		"  ⎿ \u00a0Tip: Use /btw to ask a side question without interrupting Claude",
		strings.Repeat("─", 80),
		">\u00a0",
		strings.Repeat("─", 80),
		"  Model:\u00a0智能路由\u00a0·\u00a0routing\u00a0group\u00a0|\u00a0Ctx:\u00a00\u00a0|\u00a0⎇\u00a0main\u00a0|\u00a0(+0,-0)",
		"  ⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt",
	}, "\n")

	full, _, _ := composePreformattedTranscriptWithLiveDockParts(mainStr, live)
	for _, bad := range []string{"Claude Code v2.1.346", "API Usage Billing", "pasted text", "Ran 13 commands"} {
		if strings.Contains(full, bad) {
			t.Fatalf("expected Claude boot/pasted/tool-collapse chrome %q stripped from composed screen:\n%s", bad, full)
		}
	}
}

func TestOrcaSSOTStripsANSIFromUnflushedDeltaAndFastLaneSkipsStalePTYBody(t *testing.T) {
	mainStr := preformatOrcaTranscriptMain([]string{
		"> 确认模型融合标准",
		"已完成第一轮分析。",
	})
	liveWithANSI := strings.Join([]string{
		"> 确认模型融合标准",
		"已完成第一轮分析。",
		"\x1b[1;36m### 最新进展\x1b[0m",
		"\x1b[32m- 1. 统一三维模型坐标原点与尺寸标定规范\x1b[0m",
		"⠋ 正在写入报告… 2s",
		"? for shortcuts   auto · gemini-4-neon-high · high",
	}, "\n")

	// 1. Live composition preserves unflushed body lines WITHOUT raw ANSI SGR codes so UI renders
	//    consistent rich Markdown/lists instead of flipping between raw ANSI and Markdown!
	full, _, _ := composePreformattedTranscriptWithLiveDockParts(mainStr, liveWithANSI)
	if !strings.Contains(full, "统一三维模型坐标原点与尺寸标定规范") {
		t.Fatalf("expected unflushed live line preserved, got:\n%s", full)
	}
	if strings.Contains(full, "\x1b[1;36m") || strings.Contains(full, "\x1b[32m") {
		t.Fatalf("expected cosmetic ANSI SGR codes stripped from unflushedDelta, got:\n%q", full)
	}

	// 2. Fast-lane composition (dockOnlyFromStaleFrame=true) MUST NOT overlay stale PTY body lines
	//    on top of freshly flushed JSONL mainStr, while preserving live spinner & footer dock!
	fastFull, fastDock, _, _ := composePreformattedTranscriptWithLiveDockPartsCore(mainStr, liveWithANSI, nil, true)
	if strings.Contains(fastFull, "统一三维模型坐标原点与尺寸标定规范") {
		t.Fatalf("expected fast-lane stale PTY prose skipped, got:\n%s", fastFull)
	}
	if !strings.Contains(fastFull, "正在写入报告") || !strings.Contains(fastDock, "gemini-4-neon-high") {
		t.Fatalf("expected fast-lane to preserve live spinner & dock, got full=%q dock=%q", fastFull, fastDock)
	}
}

func TestSplitOrcaScreenFooterStripsPressEscAgainRewindPromptBox(t *testing.T) {
	rule := strings.Repeat("─", 72)
	lines := []string{
		"最终复查清单全部核对无误。",
		rule,
		">",
		"",
		"press esc again to browse or rewind",
		rule,
		"? for shortcuts                                     auto · Gemini Neon · high",
	}
	mainLines, footerLines := splitOrcaScreenFooter(lines)
	joinedMain := strings.Join(mainLines, "\n")
	if strings.Contains(joinedMain, "press esc again") || strings.Contains(joinedMain, "\n>") || strings.TrimSpace(joinedMain) != "最终复查清单全部核对无误。" {
		t.Fatalf("expected idle '>' box + 'press esc again to browse or rewind' stripped from mainLines, got:\n%s", joinedMain)
	}
	if len(footerLines) == 0 {
		t.Fatalf("expected footerLines to retain bottom chrome")
	}
}

func TestClaudeCodePromptGlyphDedupToolLogStabilityAndSyntheticImageMetaFilter(t *testing.T) {
	// 1. JSONL parser must skip Claude Code `isMeta: true` skill injections & synthetic `[Image: original ...]` notes
	p := newTranscriptIncrementalParser()
	p.processJSONLine([]byte(`{"type":"user","message":{"role":"user","content":"任务：《评估OONA压测结果及后续优化需求》。请阅读并执行：C:\\Data\\starhelm-prompt.md"}}`))
	p.processJSONLine([]byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"Read"}]}}`))
	p.processJSONLine([]byte(`{"type":"user","isMeta":true,"message":{"role":"user","content":"Base directory for this skill: C:\\Users\\Admin\\.claude\\skills\\ego-browser\n\n# ego-browser\nBefore any browser task, run:"}}`))
	p.processJSONLine([]byte(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","content":"ok"},{"type":"text","text":"[Image: original 2936x1328, displayed at 2000x905. Multiply coordinates by 1.47 to map to original image.]"}]}}`))
	p.processJSONLine([]byte(`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"Bash"}]}}`))
	p.rebuildFormattedMain()
	if strings.Contains(p.mainStr, "Multiply coordinates") || strings.Contains(p.mainStr, "Base directory for this skill") {
		t.Fatalf("synthetic Claude Code meta/skill/image notes must NOT become user prompts:\n%s", p.mainStr)
	}
	if !strings.Contains(p.mainStr, "● Called 2 tool(s)") {
		t.Fatalf("expected consecutive tools merged cleanly across skipped meta notes:\n%s", p.mainStr)
	}

	// 2. Live Claude Code viewport with `❯` prompt + historical tool blocks (including description-headed
	//    Bash blocks followed by `⎿`) + `• Doodling…` / `✢ Doodling…` spinner MUST NOT duplicate the prompt
	//    or dump raw PTY tool logs on top of `● Called 2 tool(s)`, and MUST extract the spinner into dockOnly!
	live := strings.Join([]string{
		"❯\u00a0任务：《评估OONA压测结果及后续优化需求》。请阅读并执行：C:\\Data\\starhelm-prompt.md",
		`  Thought for 1m 4s, searched for 5 patterns, read 10 files · 2 failed`,
		`● Skill(ego-browser)`,
		`  ⎿  Loaded skill`,
		`● Recompute corrected AI and CloudFront request costs`,
		`  ⎿  $ python -X utf8 -c "r=6.71"`,
		`● Write(codex-work\round-01.mjs)`,
		`  ⎿  Wrote 6 lines to codex-work\round-01.mjs`,
		`      1 const task = await createTaskSpace("oona");`,
		`• Doodling… (3m 48s · ↓ 11.5k tokens)`,
		strings.Repeat("─", 80),
		"❯",
		strings.Repeat("─", 80),
		"  Model:\u00a0gemini-4-neon-high\u00a0|\u00a0Ctx:\u00a0156.0k\u00a0|\u00a0⎇\u00a0no\u00a0git",
		"  ⏵⏵ bypass permissions on (shift+tab to cycle) · esc to interrupt",
	}, "\n")

	full, dock, dockSafe, diverged := composePreformattedTranscriptWithLiveDockPartsEx(p.mainStr, live)
	if diverged {
		t.Fatalf("expected `❯` prompt to match `>` prompt in mainStr without diverging")
	}
	if cnt := strings.Count(full, "评估OONA压测结果及后续优化需求"); cnt != 1 {
		t.Fatalf("prompt duplicated (%d copies) in composed screen:\n%s", cnt, full)
	}
	if strings.Contains(full, "createTaskSpace") || strings.Contains(full, "Thought for 1m 4s") || strings.Contains(full, "Recompute corrected AI") || strings.Contains(full, "Skill(ego-browser)") {
		t.Fatalf("already-summarized PTY tool block leaked into main body (would flicker on 25ms fast-lane):\n%s", full)
	}
	if !strings.Contains(dock, "Doodling…") || !dockSafe {
		t.Fatalf("expected Claude Code `• Doodling…` spinner extracted cleanly into dockOnly live status, dockSafe=%v dock=%q", dockSafe, dock)
	}

	// 3. Genuine streaming assistant prose AFTER tool blocks MUST still be preserved!
	liveWithProse := strings.Join([]string{
		`❯ 任务：《评估OONA压测结果及后续优化需求》。请阅读并执行：C:\Data\starhelm-prompt.md`,
		`  Thought for 1m 4s, searched for 5 patterns`,
		`● Write(codex-work\round-01.mjs)`,
		`  ⎿  Wrote 6 lines`,
		`压测结果显示 /feed 接口在 200 QPS 下 P99 耗时达到 1.4s，主要瓶颈在全表扫描。`,
		`✢ Doodling… (4m 4s · ↓ 11.5k tokens)`,
		strings.Repeat("─", 80),
		"❯",
		strings.Repeat("─", 80),
	}, "\n")
	fullProse, _, _, _ := composePreformattedTranscriptWithLiveDockPartsEx(p.mainStr, liveWithProse)
	if !strings.Contains(fullProse, "P99 耗时达到 1.4s") {
		t.Fatalf("expected genuine streaming assistant prose preserved after stripping redundant tool blocks:\n%s", fullProse)
	}
	if cnt := strings.Count(fullProse, "评估OONA压测结果及后续优化需求"); cnt != 1 {
		t.Fatalf("prompt duplicated (%d copies) when streaming prose:\n%s", cnt, fullProse)
	}

	// 4. Claude Code PTY `  ▎ ` blockquote must match JSONL `│ ` blockquote (no duplicate draft reply).
	mainBq := "│ 统计了一下当前资源用量：注册账号 1.12 万，活跃设备 4.02 万。"
	liveBq := strings.Join([]string{
		"  ▎ 统计了一下当前资源用量：注册账号 1.12 万，活跃设备 4.02 万。",
		"✻ Baked for 15m 57s · done 9:46 PM",
		strings.Repeat("─", 80),
		"❯",
		strings.Repeat("─", 80),
	}, "\n")
	fullBq, _, _, _ := composePreformattedTranscriptWithLiveDockPartsEx(mainBq, liveBq)
	if cnt := strings.Count(fullBq, "统计了一下当前资源用量"); cnt != 1 {
		t.Fatalf("expected Claude Code `▎` blockquote deduped against JSONL `│` blockquote (got %d):\n%s", cnt, fullBq)
	}

	// 5. Blinking-bullet-off active tool header (`  连续十秒每秒输出一次测试进度 · 4s`) + `(ctrl+b to run in background)`
	//    after `● Called 1 tool(s) (Bash)` must NOT leak into main body on alternating 500ms blink frames.
	mainTurn2 := "> 只读继续测试实时渲染：请先用 Bash 跑一个 10 秒的只读进度统计\n● Called 1 tool(s) (Bash)"
	liveBlinkOff := strings.Join([]string{
		"  ▎ 本轮只读测试执行完成，未修改任何文件。",
		"✻ Brewed for 37s · done 10:27 PM",
		"❯\u00a0只读继续测试实时渲染：请先用 Bash 跑一个 10 秒的只读进度统计",
		"  连续十秒每秒输出一次测试进度 · 4s",
		"  ⎿  $ for i in {1..10}; do sleep 1; done (4s · 3 lines)",
		"  (ctrl+b to run in background)",
		strings.Repeat("─", 80),
		"❯",
		strings.Repeat("─", 80),
	}, "\n")
	fullBlink, _, _, _ := composePreformattedTranscriptWithLiveDockPartsEx(mainTurn2, liveBlinkOff)
	if strings.Contains(fullBlink, "连续十秒每秒输出一次测试进度") || strings.Contains(fullBlink, "ctrl+b to run in background") {
		t.Fatalf("blinking-bullet-off tool block leaked into main body:\n%s", fullBlink)
	}
	if cnt := strings.Count(fullBlink, "只读继续测试实时渲染"); cnt != 1 {
		t.Fatalf("turn-2 prompt duplicated (%d copies):\n%s", cnt, fullBlink)
	}
}

func TestCodexAndAntigravityTranscriptLiveConsistency(t *testing.T) {
	// === 1. Codex: local_shell_call tool summary + <turn_aborted>/<environment_context> filtering +
	//    `› ` prompt dedup + `• Working (12s • esc to interrupt)` dock extraction + `• Ran ...`/`• Explored ...` suppression ===
	codexJSONL := strings.Join([]string{
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>\n<cwd>D:\\mywork\\StarHelm</cwd>\n</environment_context>"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<turn_aborted>\nThe user interrupted the previous turn.\n</turn_aborted>"}]}}`,
		`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"排查 Codex 实时终端是否存在闪烁和重复提示词"}]}}`,
		`{"type":"response_item","payload":{"type":"local_shell_call","call_id":"c1","action":{"type":"exec","command":["git","status"]}}}`,
		`{"type":"response_item","payload":{"type":"function_call","name":"exec_command","arguments":"{}"}}`,
	}, "\n") + "\n"
	cp := newTranscriptIncrementalParser()
	cp.feedDeltaBytes(context.Background(), []byte(codexJSONL), true)
	cp.rebuildFormattedMain()
	if strings.Contains(cp.mainStr, "<environment_context>") || strings.Contains(cp.mainStr, "<turn_aborted>") {
		t.Fatalf("Codex injected wrapper leaked into mainStr:\n%s", cp.mainStr)
	}
	if !strings.Contains(cp.mainStr, "● Called 2 tool(s)") {
		t.Fatalf("expected Codex local_shell_call + function_call aggregated into `● Called 2 tool(s)`, got:\n%s", cp.mainStr)
	}

	codexLive := strings.Join([]string{
		"›\u00a0排查 Codex 实时终端是否存在闪烁和重复提示词",
		"• Explored 3 files",
		"  └ Read ui/app.js",
		"• Ran git status",
		"  └ M ui/app.js",
		"• Working (12s • esc to interrupt)",
		strings.Repeat("─", 80),
		"›",
		strings.Repeat("─", 80),
	}, "\n")
	fullCodex, dockCodex, dockSafeCodex, _ := composePreformattedTranscriptWithLiveDockPartsEx(cp.mainStr, codexLive)
	if cnt := strings.Count(fullCodex, "排查 Codex 实时终端是否存在闪烁和重复提示词"); cnt != 1 {
		t.Fatalf("Codex prompt duplicated (%d copies):\n%s", cnt, fullCodex)
	}
	if strings.Contains(fullCodex, "• Ran git status") || strings.Contains(fullCodex, "• Explored 3 files") {
		t.Fatalf("Codex redundant PTY tool expansion leaked below Called N tool(s):\n%s", fullCodex)
	}
	if !strings.Contains(dockCodex, "Working (12s") || !dockSafeCodex {
		t.Fatalf("expected Codex `• Working (12s • esc to interrupt)` extracted cleanly into dockOnly, dockSafe=%v dock=%q", dockSafeCodex, dockCodex)
	}

	// === 2. Antigravity (agy): preamble `<SYSTEM_MESSAGE>` filtering + assistant `> ` blockquote vs `│ ` dedup +
	//    `● Reading ...` live status dock extraction ===
	agyJSONL := strings.Join([]string{
		`{"type":"USER_INPUT","content":"The following is a <SYSTEM_MESSAGE> not actually sent by the user.\n\n<SYSTEM_MESSAGE>\nTask finished.\n</SYSTEM_MESSAGE>"}`,
		`{"type":"USER_INPUT","content":"<USER_REQUEST>\n检查 Antigravity 终端渲染一致性\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nOS: windows\n</ADDITIONAL_METADATA>"}`,
		`{"type":"PLANNER_RESPONSE","content":"已完成排查：\n\n> 结论：Antigravity 终端的引用块不应被误判为用户提问。","tool_calls":[{"name":"read_file"}]}`,
	}, "\n") + "\n"
	ap := newTranscriptIncrementalParser()
	ap.feedDeltaBytes(context.Background(), []byte(agyJSONL), true)
	ap.rebuildFormattedMain()
	if strings.Contains(ap.mainStr, "SYSTEM_MESSAGE") || strings.Contains(ap.mainStr, "not actually sent by the user") {
		t.Fatalf("Antigravity SYSTEM_MESSAGE preamble leaked into mainStr:\n%s", ap.mainStr)
	}
	agyLive := strings.Join([]string{
		"> 检查 Antigravity 终端渲染一致性",
		"> 结论：Antigravity 终端的引用块不应被误判为用户提问。",
		"● Reading D:\\mywork\\StarHelm\\ui\\app.js",
		strings.Repeat("─", 80),
		">",
		strings.Repeat("─", 80),
	}, "\n")
	fullAgy, dockAgy, dockSafeAgy, _ := composePreformattedTranscriptWithLiveDockPartsEx(ap.mainStr, agyLive)
	if cnt := strings.Count(fullAgy, "Antigravity 终端的引用块不应被误判为用户提问"); cnt != 1 {
		t.Fatalf("Antigravity assistant `> ` blockquote duplicated against JSONL `│ ` (%d copies):\n%s", cnt, fullAgy)
	}
	if !strings.Contains(dockAgy, "Reading D:\\mywork\\StarHelm\\ui\\app.js") || !dockSafeAgy {
		t.Fatalf("expected AGY `● Reading ...` live status extracted cleanly into dockOnly, dockSafe=%v dock=%q", dockSafeAgy, dockAgy)
	}
}

func TestExpandableToolDetailsOSCAndCodexZeroSpacePrompt(t *testing.T) {
	// 1. Tool details are embedded as invisible OSC metadata with secrets redacted,
	//    while visible plain text stays clean `● Called 2 tool(s) (Read, Bash)`.
	jsonl := strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":"检查工具折叠展开明细"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","name":"Read","input":{"file_path":"D:\\mywork\\StarHelm\\ui\\app.js"}},{"type":"tool_use","name":"Bash","input":{"command":"API_KEY=sk-secret-value-999999 go test ./internal/agents/..."}}]}}`,
	}, "\n") + "\n"
	p := newTranscriptIncrementalParser()
	p.feedDeltaBytes(context.Background(), []byte(jsonl), true)
	p.rebuildFormattedMain()

	if !strings.Contains(p.mainStr, "\x1b]777;sh-tools:") {
		t.Fatalf("expected OSC tool details metadata in mainStr:\n%q", p.mainStr)
	}
	plain := orcaAnsiRe.ReplaceAllString(p.mainStr, "")
	if !strings.Contains(plain, "● Called 2 tool(s) (Read, Bash)") {
		t.Fatalf("expected clean visible summary after stripping ANSI/OSC, got:\n%s", plain)
	}
	if strings.Contains(p.mainStr, "sk-secret-value-999999") {
		t.Fatalf("secret leaked into OSC tool details metadata!")
	}

	// 2. Codex zero-space first-frame prompt (`›检查工具折叠展开明细`) deduplicates cleanly against `> 检查工具折叠展开明细`.
	codexTightLive := strings.Join([]string{
		"›检查工具折叠展开明细",
		"• Working (8s • esc to interrupt)",
		strings.Repeat("─", 80),
		"›",
		strings.Repeat("─", 80),
	}, "\n")
	full, dock, dockSafe, _ := composePreformattedTranscriptWithLiveDockPartsEx(p.mainStr, codexTightLive)
	if cnt := strings.Count(orcaAnsiRe.ReplaceAllString(full, ""), "检查工具折叠展开明细"); cnt != 1 {
		t.Fatalf("Codex zero-space prompt duplicated (%d copies):\n%s", cnt, orcaAnsiRe.ReplaceAllString(full, ""))
	}
	if !strings.Contains(dock, "Working (8s") || !dockSafe {
		t.Fatalf("expected Codex Working spinner extracted to dockOnly, dockSafe=%v dock=%q", dockSafe, dock)
	}
}






