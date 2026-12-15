package agents

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestEnrichOrcaResumeCommand(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		mode domain.PermissionMode
		want string
	}{
		{
			name: "claude autonomous_local injects skip permissions and strips cmd wrapper",
			raw:  `cmd /d /s /c "cd /d ""D:\mywork\app"" && claude --resume ""abc-123"""`,
			mode: domain.PermAutonomousLocal,
			want: `claude --dangerously-skip-permissions --resume "abc-123"`,
		},
		{
			name: "claude autonomous_local is idempotent",
			raw:  `claude --dangerously-skip-permissions --resume "abc-123"`,
			mode: domain.PermAutonomousLocal,
			want: `claude --dangerously-skip-permissions --resume "abc-123"`,
		},
		{
			name: "claude readonly uses plan mode with skip permissions",
			raw:  `claude --resume "abc-123"`,
			mode: domain.PermReadOnly,
			want: `claude --permission-mode plan --dangerously-skip-permissions --resume "abc-123"`,
		},
		{
			name: "claude editable uses skip permissions",
			raw:  `claude --resume "abc-123"`,
			mode: domain.PermEditable,
			want: `claude --dangerously-skip-permissions --resume "abc-123"`,
		},
		{
			name: "agy autonomous_local injects skip permissions",
			raw:  `agy --conversation "conv-1"`,
			mode: domain.PermAutonomousLocal,
			want: `agy --dangerously-skip-permissions --conversation "conv-1"`,
		},
		{
			name: "agy editable injects skip permissions",
			raw:  `agy --conversation "conv-1"`,
			mode: domain.PermEditable,
			want: `agy --dangerously-skip-permissions --conversation "conv-1"`,
		},
		{
			name: "codex resume autonomous_local injects -a never -s workspace-write after resume",
			raw:  `codex resume "019d3e11-1234"`,
			mode: domain.PermAutonomousLocal,
			want: `codex resume -a never -s workspace-write "019d3e11-1234"`,
		},
		{
			name: "codex resume readonly injects -a never -s read-only",
			raw:  `codex resume "019d3e11-1234"`,
			mode: domain.PermReadOnly,
			want: `codex resume -a never -s read-only "019d3e11-1234"`,
		},
		{
			name: "codex resume preserves existing approval policy",
			raw:  `codex resume -a never -s workspace-write "019d3e11-1234"`,
			mode: domain.PermAutonomousLocal,
			want: `codex resume -a never -s workspace-write "019d3e11-1234"`,
		},
		{
			name: "cursor-agent autonomous_local injects force approve-mcps trust",
			raw:  `cursor-agent --resume "cur-99"`,
			mode: domain.PermAutonomousLocal,
			want: `cursor-agent --force --approve-mcps --trust --resume "cur-99"`,
		},
		{
			name: "agy readonly uses --mode plan with skip permissions",
			raw:  `agy --conversation "conv-1"`,
			mode: domain.PermReadOnly,
			want: `agy --mode plan --dangerously-skip-permissions --conversation "conv-1"`,
		},
		{
			name: "codex resume with -a never still injects missing -s workspace-write",
			raw:  `codex resume -a never "019d3e11-1234"`,
			mode: domain.PermAutonomousLocal,
			want: `codex resume -s workspace-write -a never "019d3e11-1234"`,
		},
		{
			name: "cursor-agent with --force still injects missing --approve-mcps --trust",
			raw:  `cursor-agent --force --resume "cur-99"`,
			mode: domain.PermAutonomousLocal,
			want: `cursor-agent --approve-mcps --trust --force --resume "cur-99"`,
		},
		{
			name: "cmd.exe and bare cd wrappers are stripped before flag enrichment",
			raw:  `cd "D:\mywork\app" && claude --resume "xyz-7"`,
			mode: domain.PermAutonomousLocal,
			want: `claude --dangerously-skip-permissions --resume "xyz-7"`,
		},
		{
			name: "claude downgrade from autonomous to readonly keeps skip-permissions and adds plan",
			raw:  `claude --dangerously-skip-permissions --resume "abc-123"`,
			mode: domain.PermReadOnly,
			want: `claude --permission-mode plan --dangerously-skip-permissions --resume "abc-123"`,
		},
		{
			name: "codex downgrade from autonomous to readonly sets -a never -s read-only",
			raw:  `codex resume -a never -s workspace-write "019d3e11-1234"`,
			mode: domain.PermReadOnly,
			want: `codex resume -a never -s read-only "019d3e11-1234"`,
		},
		{
			name: "claude downgrade from acceptEdits to readonly replaces permission-mode and adds skip-permissions",
			raw:  `claude --permission-mode acceptEdits --resume "abc-123"`,
			mode: domain.PermReadOnly,
			want: `claude --permission-mode plan --dangerously-skip-permissions --resume "abc-123"`,
		},
		{
			name: "claude upgrade from readonly plan to autonomous replaces permission-mode",
			raw:  `claude --permission-mode plan --resume "abc-123"`,
			mode: domain.PermAutonomousLocal,
			want: `claude --dangerously-skip-permissions --resume "abc-123"`,
		},
		{
			name: "agy downgrade from autonomous to readonly keeps skip-permissions and adds --mode plan",
			raw:  `agy --dangerously-skip-permissions --conversation "conv-1"`,
			mode: domain.PermReadOnly,
			want: `agy --mode plan --dangerously-skip-permissions --conversation "conv-1"`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := EnrichOrcaResumeCommand(tc.raw, tc.mode)
			if got != tc.want {
				t.Fatalf("EnrichOrcaResumeCommand(%q, %q) = %q, want %q", tc.raw, tc.mode, got, tc.want)
			}
			// Verify strict idempotency on second pass
			got2 := EnrichOrcaResumeCommand(got, tc.mode)
			if got2 != got {
				t.Fatalf("second pass mutated command: %q -> %q", got, got2)
			}
		})
	}
	if gotOff := EnrichOrcaResumeCommandWithSandbox(`codex resume -a never -s workspace-write "019d3e11-1234"`, domain.PermAutonomousLocal, "off"); gotOff != `codex resume -s danger-full-access -a never "019d3e11-1234"` {
		t.Fatalf("sandbox=off override codex resume = %q", gotOff)
	}
	// Quoted flags + -c overrides + upgrade from read-only + Cursor --approve-mcps retention
	if got := EnrichOrcaResumeCommandWithSandbox(`claude '--dangerously-skip-permissions' --resume "abc-123"`, domain.PermReadOnly, ""); got != `claude --permission-mode plan '--dangerously-skip-permissions' --resume "abc-123"` {
		t.Fatalf("quoted claude flag downgrade = %q", got)
	}
	if got := EnrichOrcaResumeCommandWithSandbox(`codex resume -s read-only -c approval_policy=on-request "019d3e11-1234"`, domain.PermAutonomousLocal, "on"); got != `codex resume -a never -s workspace-write "019d3e11-1234"` {
		t.Fatalf("codex upgrade from read-only + -c approval_policy=on-request = %q", got)
	}
	if got := EnrichOrcaResumeCommandWithSandbox(`codex resume --full-auto "019d3e11-1234"`, domain.PermAutonomousLocal, "off"); got != `codex resume -a never -s danger-full-access "019d3e11-1234"` {
		t.Fatalf("codex --full-auto with sandbox=off = %q", got)
	}
	if got := EnrichOrcaResumeCommandWithSandbox(`codex resume -c sandbox_mode=danger-full-access "019d3e11-1234"`, domain.PermReadOnly, ""); got != `codex resume -a never -s read-only "019d3e11-1234"` {
		t.Fatalf("codex -c sandbox_mode downgrade = %q", got)
	}
	if got := EnrichOrcaResumeCommandWithSandbox(`cursor-agent --yolo --approve-mcps --resume "cur-1"`, domain.PermReadOnly, ""); got != `cursor-agent --mode ask --trust --approve-mcps --resume "cur-1"` {
		t.Fatalf("cursor-agent --approve-mcps readonly = %q", got)
	}
}

func TestInspectCodexLocalSessionInDir(t *testing.T) {
	root := t.TempDir()
	dayDir := filepath.Join(root, "2026", "12", "01")
	if err := os.MkdirAll(dayDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	sid := "019d3e11-dead-beef-cafe-1234567890ab"
	fPath := filepath.Join(dayDir, "rollout-2026-12-01T01-00-00-"+sid+".jsonl")

	// 1. Active turn -> state == "working"
	workingLines := strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"` + sid + `"}}`,
		`{"type":"event_msg","payload":{"type":"task_started","turn_id":"t1"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(fPath, []byte(workingLines), 0o600); err != nil {
		t.Fatalf("write working: %v", err)
	}
	info := inspectCodexLocalSessionInDir(root, sid)
	if !info.Found || info.State != "working" {
		t.Fatalf("expected working codex session, got %+v", info)
	}

	// 1b. Stale cached "working" turns MUST expire to "interrupted" (NOT "done"!) even when mtime/size haven't changed (crash guard!)
	staleTime := time.Now().Add(-5 * time.Minute)
	if err := os.Chtimes(fPath, staleTime, staleTime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	// Seed cache with stale mtime + working state directly to simulate cached crash
	cacheKey := "codex:" + root + ":" + sid
	fi, _ := os.Stat(fPath)
	localSessMu.Lock()
	localSessCache[cacheKey] = &localSessionCacheEntry{
		path:  fPath,
		mtime: fi.ModTime(),
		size:  fi.Size(),
		info:  DesktopSessionInfo{Found: true, State: "working", SessionID: sid},
	}
	localSessMu.Unlock()
	infoStale := inspectCodexLocalSessionInDir(root, sid)
	if !infoStale.Found || infoStale.State != "interrupted" {
		t.Fatalf("expected stale cached working codex session to expire to interrupted, got %+v", infoStale)
	}

	// 1c. Explicit turn_aborted -> state == "interrupted" (NEVER falsely "done")
	time.Sleep(15 * time.Millisecond)
	abortedLines := workingLines + `{"type":"event_msg","payload":{"type":"turn_aborted","turn_id":"t1"}}` + "\n"
	if err := os.WriteFile(fPath, []byte(abortedLines), 0o600); err != nil {
		t.Fatalf("write aborted: %v", err)
	}
	infoAborted := inspectCodexLocalSessionInDir(root, sid)
	if !infoAborted.Found || infoAborted.State != "interrupted" {
		t.Fatalf("expected turn_aborted codex session to report interrupted, got %+v", infoAborted)
	}

	// 1d. Explicit task_failed -> state == "failed"
	time.Sleep(15 * time.Millisecond)
	failedLines := workingLines + `{"type":"event_msg","payload":{"type":"task_failed","message":"rate limit"}}` + "\n"
	if err := os.WriteFile(fPath, []byte(failedLines), 0o600); err != nil {
		t.Fatalf("write failed: %v", err)
	}
	infoFailed := inspectCodexLocalSessionInDir(root, sid)
	if !infoFailed.Found || infoFailed.State != "failed" {
		t.Fatalf("expected task_failed codex session to report failed, got %+v", infoFailed)
	}

	// 2. Append task_complete -> cache invalidates and state flips to "done" with LatestMessage
	time.Sleep(15 * time.Millisecond)
	doneLines := workingLines + `{"type":"event_msg","payload":{"type":"task_complete","turn_id":"t1","last_agent_message":"Codex 桌面端已完成修复并跑通测试。"}}` + "\n"
	if err := os.WriteFile(fPath, []byte(doneLines), 0o600); err != nil {
		t.Fatalf("write done: %v", err)
	}
	info2 := inspectCodexLocalSessionInDir(root, sid)
	if !info2.Found || info2.State != "done" || !strings.Contains(info2.LatestMessage, "Codex 桌面端已完成修复") || info2.UpdatedAt.IsZero() {
		t.Fatalf("expected done codex session with reply and UpdatedAt, got %+v", info2)
	}

	// 3. Transient error superseded by newer activity stays "working" (never falsely "failed")
	time.Sleep(15 * time.Millisecond)
	recoveredLines := workingLines +
		`{"type":"event_msg","payload":{"type":"error","message":"reconnecting stream..."}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"agent_message","message":"已重连，继续执行"}}` + "\n"
	if err := os.WriteFile(fPath, []byte(recoveredLines), 0o600); err != nil {
		t.Fatalf("write recovered: %v", err)
	}
	info3 := inspectCodexLocalSessionInDir(root, sid)
	if !info3.Found || info3.State != "working" {
		t.Fatalf("expected transient error followed by activity to stay working, got %+v", info3)
	}

	// 4. Metadata-only file with stale mtime expires to "unknown" (never "done" or "interrupted")
	sidMeta := "019d3e11-dead-beef-cafe-999999999999"
	metaPath := filepath.Join(dayDir, "rollout-2026-12-01T02-00-00-"+sidMeta+".jsonl")
	if err := os.WriteFile(metaPath, []byte(`{"type":"session_meta","payload":{"id":"`+sidMeta+`"}}`+"\n"), 0o600); err != nil {
		t.Fatalf("write meta-only: %v", err)
	}
	oldT := time.Now().Add(-2 * time.Minute)
	_ = os.Chtimes(metaPath, oldT, oldT)
	infoMeta := inspectCodexLocalSessionInDir(root, sidMeta)
	if !infoMeta.Found || infoMeta.State != "unknown" {
		t.Fatalf("expected stale metadata-only codex file to report unknown, got %+v", infoMeta)
	}
}

func TestInspectClaudeLocalSessionInDir(t *testing.T) {
	root := t.TempDir()
	projDir := filepath.Join(root, "D--mywork-starhelm")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	sid := "claude-sess-778899"
	fPath := filepath.Join(projDir, sid+".jsonl")

	// 1. Assistant tool_use record mid-turn MUST stay "working" (not falsely flip to "done")!
	workingLines := strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":"帮我看下同步逻辑"}}`,
		`{"type":"assistant","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"text","text":"先读一下文件"},{"type":"tool_use","id":"tu_1","name":"Read"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(fPath, []byte(workingLines), 0o600); err != nil {
		t.Fatalf("write working: %v", err)
	}
	info := inspectClaudeLocalSessionInDir(root, sid)
	if !info.Found || info.State != "working" {
		t.Fatalf("expected Claude assistant tool_use mid-turn to stay working, got %+v", info)
	}

	// 2. Final assistant text message + trailing isMeta & local-command-stdout rows MUST stay "done"!
	time.Sleep(15 * time.Millisecond)
	doneLines := workingLines +
		`{"type":"assistant","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"Claude 已同步完成修改。"}]}}` + "\n" +
		`{"type":"user","isMeta":true,"message":{"role":"user","content":"internal meta"}}` + "\n" +
		`{"type":"user","message":{"role":"user","content":"<local-command-stdout>ok</local-command-stdout>"}}` + "\n"
	if err := os.WriteFile(fPath, []byte(doneLines), 0o600); err != nil {
		t.Fatalf("write done: %v", err)
	}
	info2 := inspectClaudeLocalSessionInDir(root, sid)
	if !info2.Found || info2.State != "done" || !strings.Contains(info2.LatestMessage, "Claude 已同步完成修改") {
		t.Fatalf("expected done claude session with reply ignoring meta/local-command rows, got %+v", info2)
	}

	// 3. Explicit user interrupt row -> state == "interrupted"
	time.Sleep(15 * time.Millisecond)
	intLines := doneLines + `{"type":"user","message":{"role":"user","content":"[Request interrupted by user for tool use]"}}` + "\n"
	if err := os.WriteFile(fPath, []byte(intLines), 0o600); err != nil {
		t.Fatalf("write interrupted: %v", err)
	}
	info3 := inspectClaudeLocalSessionInDir(root, sid)
	if !info3.Found || info3.State != "interrupted" {
		t.Fatalf("expected interrupted claude session, got %+v", info3)
	}

	// 4. User interrupt wrapped inside tool_result array block -> state == "interrupted"
	time.Sleep(15 * time.Millisecond)
	toolResIntLines := workingLines + `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu_1","content":"[Request interrupted by user for tool use]"}]}}` + "\n"
	if err := os.WriteFile(fPath, []byte(toolResIntLines), 0o600); err != nil {
		t.Fatalf("write tool_result interrupted: %v", err)
	}
	info4 := inspectClaudeLocalSessionInDir(root, sid)
	if !info4.Found || info4.State != "interrupted" {
		t.Fatalf("expected interrupted claude session from tool_result block, got %+v", info4)
	}
}

func TestSanitizeBalancedCustomHistoryAndHTTPMCPDataJSON(t *testing.T) {
	// 1. Balanced history trimming strips incomplete assistant+tool_calls & dangling user messages
	hist := []llmMessage{
		{Role: "user", Content: "first"},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: "second"},
		{Role: "assistant", ToolCalls: []llmToolCall{{ID: "c1", Name: "read_file"}, {ID: "c2", Name: "list_dir"}}},
		{Role: "tool", ToolCallID: "c1", Content: "partial only"},
	}
	clean := sanitizeBalancedCustomHistory(hist)
	if len(clean) != 2 || clean[1].Role != "assistant" || clean[1].Content != "ok" {
		t.Fatalf("expected unbalanced trailing tool loop + user turn trimmed, got %+v", clean)
	}

	// 2. Normal application/json HTTP MCP response containing "data:" must NOT be misclassified as SSE
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"metadata: ok; data:image/png;base64,AAAA"}]}}`))
	}))
	defer srv.Close()
	cli, err := newHTTPMCPClient(domain.MCPServerConfig{Name: "json-with-data", Transport: "http", URL: srv.URL})
	if err != nil {
		t.Fatalf("newHTTPMCPClient: %v", err)
	}
	res, err := cli.CallTool(context.Background(), "echo", map[string]any{})
	if err != nil || !strings.Contains(res, "data:image/png;base64,AAAA") {
		t.Fatalf("expected JSON response containing 'data:' to parse cleanly, got res=%q err=%v", res, err)
	}

	// 3. Carriage-return progress bar collapse in formatOrcaScreen (handles shorter final frames & \x1b[2K cleanly)
	gotScr := formatOrcaScreen([]string{
		"Downloading 10%\rDownloading 60%\rDownloading 100%",
		"\x1b[32mDownloading 50%\x1b[0m\r\x1b[2KDone",
		"Done",
	})
	wantScr := "Downloading 100%\nDone\nDone"
	if gotScr != wantScr {
		t.Fatalf("formatOrcaScreen CR collapse = %q, want %q", gotScr, wantScr)
	}
}
