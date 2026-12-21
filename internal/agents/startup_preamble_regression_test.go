package agents

import (
	"strings"
	"testing"
)

func TestCleanOrcaStartupPreamble_ANSIDupWrappedPromptAndSandwichedPartialLogo(t *testing.T) {
	rule := strings.Repeat("─", 80)
	// Exact reproduction of Antigravity CLI startup glitch:
	// ANSI-colored `> ` prompt, sandwiched broken rainbow logo (missing CLI header), rule, and wrapped duplicate prompt.
	raw := strings.Join([]string{
		"\x1b[38;2;96;165;250m> \x1b[0m任务：《【服务端/后台】Darwin 通知运营列表截断、定时快照与万人上限及点击观测修复》。请阅读并执行：C:\\Data\\starhelm-prompt.md",
		"    \x1b[38;2;74;222;128m▀\x1b[38;2;56;189;248m▀\x1b[38;2;99;102;241m▀\x1b[38;2;168;85;247m▀\x1b[38;2;192;132;252m▀\x1b[38;2;244;114;182m▀\x1b[0m       fzx1623447144@gmail.com (Google AI Ultra)",
		"  \x1b[38;2;74;222;128m▄▀\x1b[0m    \x1b[38;2;148;163;184m▀▄\x1b[0m",
		rule,
		"\x1b[38;2;96;165;250m> \x1b[0m任务：《【服务端/后台】Darwin",
		"  通知运营列表截断、定时快照与万人上限及点击观测修复》。请阅读并执行：C:\\Data\\starhelm-prompt.md",
	}, "\n")

	cleaned := CleanOrcaStartupPreamble(raw)
	if cnt := strings.Count(cleaned, "starhelm-prompt.md"); cnt != 1 {
		t.Fatalf("expected exactly 1 prompt after CleanOrcaStartupPreamble, got %d:\n%s", cnt, cleaned)
	}
	if strings.Contains(cleaned, "Google AI Ultra") || strings.Contains(cleaned, "▄▀") {
		t.Fatalf("expected sandwiched broken rainbow logo to be stripped, got:\n%s", cleaned)
	}

	// Also verify orphan partial logo without CLI header above a single prompt is stripped
	orphan := strings.Join([]string{
		"    ▀▀▀▀▀▀       fzx1623447144@gmail.com (Google AI Ultra)",
		"  ▄▀    ▀▄",
		rule,
		"> 任务：《单次提示词》",
	}, "\n")
	cleanedOrphan := CleanOrcaStartupPreamble(orphan)
	if strings.Contains(cleanedOrphan, "▀▀▀▀▀▀") || strings.Contains(cleanedOrphan, "▄▀") {
		t.Fatalf("expected orphan partial logo above prompt to be stripped, got:\n%s", cleanedOrphan)
	}
	if !strings.Contains(cleanedOrphan, "> 任务：《单次提示词》") {
		t.Fatalf("expected prompt preserved, got:\n%s", cleanedOrphan)
	}

	// Verify extractOrcaCurrentActivity never leaks pixel logo legs (`▄▀ ▀▄`) or raw prompts to sidebar
	act := extractOrcaCurrentActivity(strings.Split(raw, "\n"))
	if strings.ContainsAny(act, "▄▀█") || strings.Contains(act, "Google AI") || strings.HasPrefix(act, "> ") {
		t.Fatalf("extractOrcaCurrentActivity leaked startup logo/prompt into sidebar subtitle: %q", act)
	}

	// Verify SSOT composition (mainStr from JSONL + liveScreen with partial rainbow logo + same prompt)
	// NEVER treats the rainbow logo / email line as unflushed delta or duplicates the prompt!
	mainStr := "> 任务：《确认活动页在App不改版下的分页方案》。请阅读并执行：C:\\Data\\starhelm-prompt.md"
	liveBoot := strings.Join([]string{
		"    ▀▀▀▀▀▀       fzx1623447144@gmail.com (Google AI Ultra)",
		"  ▄▀    ▀▄",
		rule,
		mainStr,
		rule,
		">",
		rule,
		"esc to cancel",
	}, "\n")
	composed := composePreformattedTranscriptWithLiveDock(mainStr, liveBoot)
	if cnt := strings.Count(composed, "starhelm-prompt.md"); cnt != 1 {
		t.Fatalf("composePreformattedTranscriptWithLiveDock duplicated prompt (%d):\n%s", cnt, composed)
	}
	if strings.Contains(composed, "Google AI Ultra") || strings.Contains(composed, "▀▀▀▀▀▀") || strings.Contains(composed, "▄▀") {
		t.Fatalf("composePreformattedTranscriptWithLiveDock leaked startup logo:\n%s", composed)
	}

	// Verify MergeOrcaScreenHistory prefix path cleans duplicate startup prompt + sandwiched logo
	mergedPrefix := MergeOrcaScreenHistory(mainStr, mainStr+"\n"+liveBoot)
	if cnt := strings.Count(mergedPrefix, "starhelm-prompt.md"); cnt != 1 {
		t.Fatalf("MergeOrcaScreenHistory prefix path duplicated prompt (%d):\n%s", cnt, mergedPrefix)
	}
	if strings.Contains(mergedPrefix, "Google AI Ultra") || strings.Contains(mergedPrefix, "▄▀") {
		t.Fatalf("MergeOrcaScreenHistory prefix path leaked logo:\n%s", mergedPrefix)
	}
}
