package agents

import (
	"os"
	"path/filepath"
	"testing"
)

func TestExtractOrcaScreenResumeCommandWithLiveFooter(t *testing.T) {
	screen := `
建议先拿 OONA 5 仓（6 条生产流水线）试点拆通。

Resume with -c (or command below):
agy --conversation=dea36df1-2289-42cd-b31d-84b04be73e96
────────────────────────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────────────────────────
? for shortcuts                                    auto · Gemini 4 Neon · high
🤖 Gemini 4 Neon (High)                        💾 638.9K/1.0M (60.9%) >200k
`
	// Live TUI dock is still present -> ExtractOrcaExitedResumeCommand MUST return false (not exited)
	if _, exited := ExtractOrcaExitedResumeCommand(screen); exited {
		t.Fatalf("expected ExtractOrcaExitedResumeCommand to return false while TUI dock is visible")
	}
	// Passive screen extractor MUST still capture the official resume banner command
	got := ExtractOrcaScreenResumeCommand(screen)
	want := `agy --conversation=dea36df1-2289-42cd-b31d-84b04be73e96`
	if got != want {
		t.Fatalf("ExtractOrcaScreenResumeCommand = %q, want %q", got, want)
	}

	// Markdown inline code fence without official header must NOT match
	prose := "你可以手动运行：\n`agy --conversation=dea36df1-2289-42cd-b31d-84b04be73e96`\n"
	if got := ExtractOrcaScreenResumeCommand(prose); got != "" {
		t.Fatalf("expected prose without official header to return empty, got %q", got)
	}
}

func TestPickBestOrcaSearchResumeCmdDirectLocalPromptAndTranscript(t *testing.T) {
	// 1. Direct user prompt snippet match when CLI auto-summarized h.Title into a shorter phrase
	hit := orcaSearchHit{
		Agent:         "antigravity",
		SessionID:     "dea36df1-2289-42cd-b31d-84b04be73e96",
		Title:         "生产发布流水线评审卡点配置",
		Cwd:           `D:\赢他科技`,
		ResumeCommand: `agy --conversation "dea36df1-2289-42cd-b31d-84b04be73e96"`,
	}
	hit.Evidence.Role = "user"
	hit.Evidence.Snippet = "[[生产发布流水线增加发布节点评审卡点]]。\n\n[[生产发布流水线增加发布节点评审卡点]]。\n审批人：朱晨/冯彰显 二选一\n\n【任务回写约束：硬禁写入】本任务由星舵统一验收与回写…"

	got := pickBestOrcaSearchResumeCmd(
		[]orcaSearchHit{hit},
		"loc_47e1c94e",
		"生产发布流水线增加发布节点评审卡点。",
		"D:/赢他科技",
		nil,
	)
	if got != `agy --conversation "dea36df1-2289-42cd-b31d-84b04be73e96"` {
		t.Fatalf("expected direct user prompt snippet to match, got %q", got)
	}

	// 2. Assistant-only casual mention with no StarHelm marker & unrelated title must NOT match
	assistantHit := hit
	assistantHit.Evidence.Role = "assistant"
	assistantHit.Evidence.Snippet = "[[生产发布流水线增加发布节点评审卡点]]这个方案下周再看。"
	if got := pickBestOrcaSearchResumeCmd(
		[]orcaSearchHit{assistantHit},
		"loc_47e1c94e",
		"生产发布流水线增加发布节点评审卡点。",
		"D:/赢他科技",
		nil,
	); got != "" {
		t.Fatalf("expected assistant-only mention without StarHelm marker to be rejected, got %q", got)
	}

	// 3. Unrelated workspace Cwd must NOT hijack
	wrongCwd := hit
	wrongCwd.Cwd = `D:\other-repo`
	if got := pickBestOrcaSearchResumeCmd(
		[]orcaSearchHit{wrongCwd},
		"loc_47e1c94e",
		"生产发布流水线增加发布节点评审卡点。",
		"D:/赢他科技",
		nil,
	); got != "" {
		t.Fatalf("expected wrong workspace cwd to be rejected, got %q", got)
	}

	// 4. Transcript Turn-1 <USER_REQUEST> title prefix match works even when snippet is truncated/empty
	tmpDir := t.TempDir()
	tp := filepath.Join(tmpDir, "transcript_full.jsonl")
	line1 := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"<USER_REQUEST>\n生产发布流水线增加发布节点评审卡点。\n\n审批人：朱晨/冯彰显\n</USER_REQUEST>"}` + "\n"
	if err := os.WriteFile(tp, []byte(line1), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	tpHit := orcaSearchHit{
		Agent:         "antigravity",
		SessionID:     "dea36df1-2289-42cd-b31d-84b04be73e96",
		Title:         "生产发布流水线评审卡点配置",
		Cwd:           `D:\赢他科技`,
		ResumeCommand: `agy --conversation "dea36df1-2289-42cd-b31d-84b04be73e96"`,
	}
	tpHit.Source.FilePath = tp
	tpHit.Evidence.Role = "assistant"
	tpHit.Evidence.Snippet = "前置条件部分满足"
	gotTP := pickBestOrcaSearchResumeCmd(
		[]orcaSearchHit{tpHit},
		"loc_47e1c94e",
		"生产发布流水线增加发布节点评审卡点。",
		"D:/赢他科技",
		nil,
	)
	if gotTP != `agy --conversation "dea36df1-2289-42cd-b31d-84b04be73e96"` {
		t.Fatalf("expected Turn-1 transcript title match to recover resumeCmd, got %q", gotTP)
	}
}
