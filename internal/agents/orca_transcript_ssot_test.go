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

