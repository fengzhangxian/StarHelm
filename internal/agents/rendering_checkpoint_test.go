package agents

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseOrcaTerminalQuestionPreservesAIContextAndMultilinePrompt(t *testing.T) {
	tail := []string{
		"> 请确认社区推荐标签同步方案",
		"我已经核对了线上接口与后台代码，发现两种兼容路径：",
		"- 方案 A：保留老字段，同时新增新标签数组字段（零破坏升级）",
		"- 方案 B：直接替换旧字段，需要同步发布客户端",
		"Question 1/2: 请问本次迭代你希望采用哪种兼容方案",
		"以便我立即开始改码并补充测试？",
		"❯ 1. [x] 方案 A（推荐）：保留老字段零破坏升级",
		"  2. [ ] 方案 B：直接替换旧字段",
		"  3. [ ] Write-in...",
		"↑/↓ navigate · space toggle · enter submit · esc to cancel",
	}
	pq := parseOrcaTerminalQuestion(tail, "")
	if !pq.HasInteractiveMenu {
		t.Fatalf("expected HasInteractiveMenu=true")
	}
	if !pq.MultiSelect {
		t.Fatalf("expected MultiSelect=true")
	}
	if !strings.Contains(pq.Prompt, "以便我立即开始改码并补充测试") {
		t.Fatalf("expected multi-line wrapped question captured, got %q", pq.Prompt)
	}
	if !strings.Contains(pq.Context, "方案 A：保留老字段") || !strings.Contains(pq.Context, "方案 B：直接替换旧字段") {
		t.Fatalf("expected full pre-question AI prose in Context, got %q", pq.Context)
	}
	if len(pq.Options) != 2 {
		t.Fatalf("expected 2 non-writein options, got %d: %v", len(pq.Options), pq.Options)
	}
}

func TestRenderingHygieneFixes(t *testing.T) {
	// 1. \r\x1b[2K clears erased spinner frame instead of resurrecting stale text
	if got := collapseTerminalCarriageReturns("⠋ Working...\r\x1b[2K"); got != "" {
		t.Fatalf("expected erased line empty, got %q", got)
	}
	// 2. CommonMark closing fence rejects trailing text
	open, _, _ := orcaOpenFenceState([]string{"```go", "fmt.Println(1)", "``` not-a-closer"})
	if !open {
		t.Fatalf("expected fence to remain open when closer has trailing text")
	}
	open2, _, _ := orcaOpenFenceState([]string{"```go", "fmt.Println(1)", "```   "})
	if open2 {
		t.Fatalf("expected fence to close on valid closer")
	}
	// 3. Markdown H1 '# 标题' must NOT be treated as a shell prompt
	if orcaShellPromptRe.MatchString("# 结论总结") {
		t.Fatalf("Markdown H1 should not match orcaShellPromptRe")
	}
	// 4. Consecutive tool calls collapse into one grouped line in parseAgentTranscriptLines
	tmp := filepath.Join(t.TempDir(), "transcript_full.jsonl")
	lines := strings.Join([]string{
		`{"type":"USER_INPUT","content":"分析问题"}`,
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_file"}]}`,
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_file"},{"name":"run_command"}]}`,
		`{"type":"PLANNER_RESPONSE","tool_calls":[{"name":"read_file"}]}`,
		`{"type":"PLANNER_RESPONSE","content":"已经完成分析。"}`,
	}, "\n")
	if err := os.WriteFile(tmp, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	parsed := parseAgentTranscriptLines(context.Background(), tmp)
	joined := strings.Join(parsed, "\n")
	if strings.Count(joined, "● Called ") != 1 {
		t.Fatalf("expected consecutive tool calls grouped into 1 line, got:\n%s", joined)
	}
	if !strings.Contains(joined, "● Called 4 tool(s) (read_file×3, run_command)") {
		t.Fatalf("unexpected grouped tool summary:\n%s", joined)
	}
	// 5. \r\x1b[K clears spinner line too (not only \x1b[2K)
	if got := collapseTerminalCarriageReturns("⠋ Loading...\r\x1b[K"); got != "" {
		t.Fatalf("expected \\r\\x1b[K cleared empty, got %q", got)
	}
	// 6. stripOrcaInputBoxFooter strips ANSI-styled input boxes cleanly
	boxLines := []string{
		"真实输出内容",
		"\x1b[90m────────────────────────\x1b[0m",
		"\x1b[36m>\x1b[0m 未发送草稿",
	}
	if cut := stripOrcaInputBoxFooter(boxLines, len(boxLines), true); cut != 1 {
		t.Fatalf("expected ANSI input box stripped to cut=1, got %d", cut)
	}
	// 7. spliceOrcaMainSafe must not treat spaced fence opener as closer
	spliced := spliceOrcaMainSafe([]string{"```go", "x := 1"}, []string{"``` go", "y := 2"})
	if open, _, _ := orcaOpenFenceState(spliced); open {
		t.Fatalf("expected spliceOrcaMainSafe to close fence safely, got %v", spliced)
	}
	// 8. Fullwidth "Your answer：" detected as InWriteInMode
	pqFull := parseOrcaTerminalQuestion([]string{
		"Question 1/1: 请输入备注",
		"1. 方案A",
		"Your answer：自定义备注",
	}, "")
	if !pqFull.InWriteInMode {
		t.Fatalf("expected fullwidth Your answer： to set InWriteInMode=true")
	}
}
