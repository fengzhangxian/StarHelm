package agents

import (
	"encoding/json"
	"slices"
	"testing"

	"starhelm/internal/domain"
)

func TestBuildAgyHeadlessArgsDeniesShellCommands(t *testing.T) {
	extractDeny := func(args []string) []string {
		t.Helper()
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--settings" {
				var obj struct {
					Permissions struct {
						Deny []string `json:"deny"`
					} `json:"permissions"`
				}
				if err := json.Unmarshal([]byte(args[i+1]), &obj); err != nil {
					t.Fatalf("unmarshal --settings: %v", err)
				}
				return obj.Permissions.Deny
			}
		}
		t.Fatalf("missing --settings flag in args: %v", args)
		return nil
	}

	argsRO, _ := BuildAgyHeadlessArgs(HeadlessTurnSpec{
		StationID:          domain.StationAgy,
		Mode:               HeadlessModeEphemeral,
		AllowReadOnlyTools: true,
	})
	denyRO := extractDeny(argsRO)
	if !slices.Contains(denyRO, "command(*)") {
		t.Fatalf("expected command(*) denied in read-only headless agy args to prevent Windows Terminal flashes, got: %v", denyRO)
	}
	if slices.Contains(denyRO, "read_file(*)") {
		t.Fatalf("expected read_file(*) kept available when AllowReadOnlyTools=true, got: %v", denyRO)
	}

	argsNoTools, _ := BuildAgyHeadlessArgs(HeadlessTurnSpec{
		StationID:          domain.StationAgy,
		Mode:               HeadlessModeEphemeral,
		AllowReadOnlyTools: false,
	})
	denyNoTools := extractDeny(argsNoTools)
	if !slices.Contains(denyNoTools, "command(*)") || !slices.Contains(denyNoTools, "read_file(*)") {
		t.Fatalf("expected both command(*) and read_file(*) denied when AllowReadOnlyTools=false, got: %v", denyNoTools)
	}
}

func TestAgyIsolatedMCPEnvDisablesAutoUpdate(t *testing.T) {
	t.Setenv("AGY_CLI_DISABLE_AUTO_UPDATE", "")
	t.Setenv("ORCA_PANE_KEY", "pane_leak_1")
	t.Setenv("ORCA_AGENT_HOOK_PORT", "12345")
	env, cleanup := AgyIsolatedMCPEnv()
	defer cleanup()
	if !slices.Contains(env, "AGY_CLI_DISABLE_AUTO_UPDATE=true") {
		t.Fatalf("expected AGY_CLI_DISABLE_AUTO_UPDATE=true in AgyIsolatedMCPEnv to stop agy --bg-updater Windows Terminal flashes, got: %v", env)
	}
	for _, kv := range env {
		if kv == "ORCA_PANE_KEY=pane_leak_1" || kv == "ORCA_AGENT_HOOK_PORT=12345" {
			t.Fatalf("expected Orca hook env vars stripped in isolated agy env, found: %s", kv)
		}
	}
	argsRO, _ := BuildAgyHeadlessArgs(HeadlessTurnSpec{
		StationID:          domain.StationAgy,
		Mode:               HeadlessModeEphemeral,
		AllowReadOnlyTools: true,
	})
	if !slices.Contains(argsRO, "--no-server") {
		t.Fatalf("expected --no-server in headless agy args to prevent detached server console flash, got: %v", argsRO)
	}
}

func TestBuildHeadlessArgsFullCapabilities(t *testing.T) {
	// 1. Antigravity: no deny list, no --disable-slash-commands, allowNonWorkspaceAccess=true
	agyArgs, _ := BuildAgyHeadlessArgs(HeadlessTurnSpec{
		StationID:             domain.StationAgy,
		Mode:                  HeadlessModePersistent,
		AllowFullCapabilities: true,
	})
	if slices.Contains(agyArgs, "--disable-slash-commands") {
		t.Fatalf("full-capability agy must not disable slash commands: %v", agyArgs)
	}
	for i := 0; i+1 < len(agyArgs); i++ {
		if agyArgs[i] == "--settings" {
			var obj map[string]any
			if err := json.Unmarshal([]byte(agyArgs[i+1]), &obj); err != nil {
				t.Fatalf("unmarshal agy settings: %v", err)
			}
			if _, hasPerm := obj["permissions"]; hasPerm {
				t.Fatalf("full-capability agy must not emit permissions.deny restrictions: %v", obj)
			}
			if obj["allowNonWorkspaceAccess"] != true {
				t.Fatalf("expected allowNonWorkspaceAccess=true: %v", obj)
			}
		}
	}

	// 2. Claude Code: no --strict-mcp-config, no --permission-mode plan, no --tools Read,Grep,Glob
	claudeArgs, _ := BuildClaudeHeadlessArgs(HeadlessTurnSpec{
		StationID:             domain.StationClaude,
		Mode:                  HeadlessModePersistent,
		AllowFullCapabilities: true,
	}, false)
	for _, forbidden := range []string{"--strict-mcp-config", "--permission-mode", "--tools", "--allowedTools", "--disable-slash-commands"} {
		if slices.Contains(claudeArgs, forbidden) {
			t.Fatalf("full-capability claude must not include %s: %v", forbidden, claudeArgs)
		}
	}

	// 3. Codex: -s danger-full-access instead of read-only
	codexArgs, _ := BuildCodexHeadlessArgs(HeadlessTurnSpec{
		StationID:             domain.StationCodex,
		Mode:                  HeadlessModePersistent,
		AllowFullCapabilities: true,
	}, false)
	if !slices.Contains(codexArgs, "danger-full-access") || slices.Contains(codexArgs, "read-only") {
		t.Fatalf("expected danger-full-access sandbox for full-capability codex: %v", codexArgs)
	}

	// 4. Cursor: --force + --approve-mcps instead of --mode ask
	cursorArgs, _ := BuildCursorHeadlessSingleTurnArgs(HeadlessTurnSpec{
		StationID:             domain.StationCursor,
		Mode:                  HeadlessModePersistent,
		AllowFullCapabilities: true,
	})
	if !slices.Contains(cursorArgs, "--force") || !slices.Contains(cursorArgs, "--approve-mcps") || slices.Contains(cursorArgs, "ask") {
		t.Fatalf("expected --force and --approve-mcps (no ask mode) for full-capability cursor: %v", cursorArgs)
	}
}

func TestAgyAndClaudeStreamLineParsers(t *testing.T) {
	// 1. Antigravity stream-json split across arbitrary chunk boundaries with tool call between responses
	var agyPartials []string
	ap := &agyStreamLineParser{
		onPartial: func(s string) { agyPartials = append(agyPartials, s) },
	}
	rawAgy := `{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"先查一下"}}` + "\n" +
		`{"event":"step_update","step_update":{"step_type":"tool_call","name":"yunxiao"}}` + "\n" +
		`{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"结论：建议派给张三"}}` + "\n" +
		`{"event":"result","result":{"status":"SUCCESS","response":"结论：建议派给张三"}}` + "\n"
	// Feed in small irregular chunks to verify cross-chunk NDJSON buffering
	for i := 0; i < len(rawAgy); i += 19 {
		end := i + 19
		if end > len(rawAgy) {
			end = len(rawAgy)
		}
		ap.feed([]byte(rawAgy[i:end]))
	}
	ap.flush()
	if len(agyPartials) < 3 {
		t.Fatalf("expected incremental agy partial callbacks, got %#v", agyPartials)
	}
	if agyPartials[0] != "先查一下" {
		t.Fatalf("unexpected first partial: %q", agyPartials[0])
	}
	if agyPartials[1] != "先查一下\n\n结论：建议派给张三" {
		t.Fatalf("expected paragraph break across tool call, got %q", agyPartials[1])
	}
	if ap.finalResult != "结论：建议派给张三" {
		t.Fatalf("unexpected final result: %q", ap.finalResult)
	}

	// 2. Claude stream-json partial deltas
	var claudePartials []string
	cp := &claudeStreamLineParser{
		onPartial: func(s string) { claudePartials = append(claudePartials, s) },
	}
	rawClaude := `{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"你好"}}}` + "\n" +
		`{"type":"stream_event","event":{"type":"content_block_delta","delta":{"type":"text_delta","text":"，世界"}}}` + "\n" +
		`{"type":"result","is_error":false,"result":"你好，世界"}` + "\n"
	cp.feed([]byte(rawClaude))
	cp.flush()
	if len(claudePartials) != 3 || claudePartials[0] != "你好" || claudePartials[1] != "你好，世界" || cp.finalResult != "你好，世界" {
		t.Fatalf("unexpected claude streaming callbacks: %#v (final=%q)", claudePartials, cp.finalResult)
	}
}

func TestNativeResumeAndActivityCapture(t *testing.T) {
	// 1. Verify --conversation and --resume flags when AllowFullCapabilities + ResumeSessionID
	agyArgs, _ := BuildAgyHeadlessArgs(HeadlessTurnSpec{
		StationID:             domain.StationAgy,
		Mode:                  HeadlessModePersistent,
		AllowFullCapabilities: true,
		ResumeSessionID:       "conv-1234",
	})
	if !slices.Contains(agyArgs, "--conversation") || !slices.Contains(agyArgs, "conv-1234") {
		t.Fatalf("expected --conversation conv-1234 in agy args: %v", agyArgs)
	}
	claudeArgs, _ := BuildClaudeHeadlessArgs(HeadlessTurnSpec{
		StationID:             domain.StationClaude,
		Mode:                  HeadlessModePersistent,
		AllowFullCapabilities: true,
		ResumeSessionID:       "sess-5678",
	}, false)
	if !slices.Contains(claudeArgs, "--resume") || !slices.Contains(claudeArgs, "sess-5678") {
		t.Fatalf("expected --resume sess-5678 in claude args: %v", claudeArgs)
	}

	// 2. Verify agy parser captures conversation_id and tool activity
	var capturedID string
	var activities []string
	ap := &agyStreamLineParser{
		onSessionID: func(id string) { capturedID = id },
		onActivity:  func(a string) { activities = append(activities, a) },
	}
	ap.feed([]byte(`{"event":"init","init":{"conversation_id":"conv-xyz-999"}}` + "\n" +
		`{"event":"step_update","step_update":{"step_type":"tool","tool_name":"mcp_yunxiao__search_workitems"}}` + "\n" +
		`{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"查到了"}}` + "\n"))
	ap.flush()
	if capturedID != "conv-xyz-999" {
		t.Fatalf("expected captured conversation_id conv-xyz-999, got %q", capturedID)
	}
	if len(activities) < 2 || !slices.Contains(activities, "正在调用 yunxiao__search_workitems…") {
		t.Fatalf("expected humanized tool activity, got %#v", activities)
	}
	if activities[len(activities)-1] != "" {
		t.Fatalf("expected activity cleared once text_delta arrives, got %#v", activities)
	}
}
