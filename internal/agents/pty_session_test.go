package agents

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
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
