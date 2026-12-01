package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestCodexArgsAndStreamParsing(t *testing.T) {
	// First turn autonomous_local
	args := buildCodexArgs(RunSpec{
		WorkDir:        "/tmp/repo",
		Model:          "gpt-5.4",
		Effort:         "high",
		PermissionMode: domain.PermAutonomousLocal,
	}, "")
	joined := strings.Join(args, " ")
	for _, want := range []string{"exec", "--json", "--skip-git-repo-check", "-C /tmp/repo", "-m gpt-5.4", "-s workspace-write", `approval_policy="never"`, "--trust"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected codex args to contain %q, got %q", want, joined)
		}
	}
	if args[len(args)-1] != "-" {
		t.Fatalf("expected stdin '-' sentinel at end, got %v", args)
	}

	// Readonly mode
	roArgs := buildCodexArgs(RunSpec{PermissionMode: domain.PermReadOnly}, "")
	if !strings.Contains(strings.Join(roArgs, " "), "-s read-only") {
		t.Fatalf("expected read-only sandbox flag, got %v", roArgs)
	}

	// Resume turn
	resArgs := buildCodexArgs(RunSpec{PermissionMode: domain.PermAutonomousLocal, Model: "o3"}, "thr-123")
	resJoined := strings.Join(resArgs, " ")
	if !strings.HasPrefix(resJoined, "exec resume --json") || !strings.HasSuffix(resJoined, "thr-123 -") {
		t.Fatalf("unexpected codex resume args: %q", resJoined)
	}

	// Stream JSONL parsing
	var events []AgentEvent
	sess := &streamSession{
		spec: RunSpec{TaskID: "t1", RunID: "r1", StationID: domain.StationCodex},
		emit: func(ev AgentEvent) { events = append(events, ev) },
	}
	lines := []string{
		`{"type":"thread.started","thread_id":"thr-abc-999"}`,
		`{"type":"item.completed","item":{"type":"reasoning","text":"Checking files"}}`,
		`{"type":"item.completed","item":{"type":"command_execution","command":"go test ./...","exit_code":0,"status":"completed"}}`,
		`{"type":"item.completed","item":{"type":"file_change","changes":[{"path":"main.go","kind":"update"}]}}`,
		`{"type":"item.completed","item":{"type":"agent_message","text":"All checks passed."}}`,
	}
	for _, ln := range lines {
		if !parseCodexStreamLine(sess, ln) {
			t.Fatalf("expected parseCodexStreamLine to handle: %s", ln)
		}
	}
	if sess.SessionID() != "thr-abc-999" {
		t.Fatalf("expected captured thread_id thr-abc-999, got %q", sess.SessionID())
	}
	if !strings.Contains(sess.summary.String(), "All checks passed.") {
		t.Fatalf("expected agent_message in summary, got %q", sess.summary.String())
	}
}

func TestCursorArgsAndStreamParsing(t *testing.T) {
	args := BuildCursorHeadlessArgs(RunSpec{
		WorkDir:        "/tmp/ws",
		Model:          "claude-4-sonnet",
		PermissionMode: domain.PermAutonomousLocal,
		Sandbox:        "on",
	}, "chat-77")
	joined := strings.Join(args, " ")
	for _, want := range []string{"-p", "--output-format stream-json", "--stream-partial-output", "--workspace /tmp/ws", "--resume chat-77", "--model claude-4-sonnet", "--force", "--approve-mcps", "--trust", "--sandbox enabled"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected cursor args to contain %q, got %q", want, joined)
		}
	}

	roArgs := BuildCursorHeadlessArgs(RunSpec{PermissionMode: domain.PermReadOnly}, "")
	if !strings.Contains(strings.Join(roArgs, " "), "--mode ask") {
		t.Fatalf("expected --mode ask for readonly, got %v", roArgs)
	}

	var events []AgentEvent
	sess := &streamSession{
		spec: RunSpec{TaskID: "t2", RunID: "r2", StationID: domain.StationCursor},
		emit: func(ev AgentEvent) { events = append(events, ev) },
	}
	lines := []string{
		`{"type":"system","subtype":"init","session_id":"cur-sess-1","model":"auto"}`,
		`{"type":"tool_call","subtype":"started","tool_call":{"readToolCall":{"args":{"path":"README.md"}}}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"Hello "}]}}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"Hello world!","session_id":"cur-sess-1"}`,
	}
	for _, ln := range lines {
		if !parseCursorStreamLine(sess, ln) {
			t.Fatalf("expected parseCursorStreamLine to handle: %s", ln)
		}
	}
	if sess.SessionID() != "cur-sess-1" {
		t.Fatalf("expected session_id cur-sess-1, got %q", sess.SessionID())
	}
	if strings.TrimSpace(sess.summary.String()) != "Hello world!" {
		t.Fatalf("expected final result summary, got %q", sess.summary.String())
	}
}

func TestCustomAgentOpenAIToolLoopAndWorkspaceContainment(t *testing.T) {
	workDir := t.TempDir()
	var turnCount atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.Error(w, "bad path", http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		n := turnCount.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		if n == 1 {
			// Emit two tool calls: one valid write_file inside workspace, one illegal escape attempt
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"write_file\",\"arguments\":\"{\\\"path\\\":\\\"hello.txt\\\",\\\"content\\\":\\\"starhelm-ok\\\"}\"}}]}}]}\n\n")
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"call_2\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"../outside.txt\\\"}\"}}]}}]}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			if flusher != nil {
				flusher.Flush()
			}
			return
		}
		// Turn 2: verify tool outputs were sent back
		if !strings.Contains(string(body), "starhelm-ok") && !strings.Contains(string(body), "hello.txt") {
			t.Errorf("expected write_file result in second request body: %s", string(body))
		}
		if !strings.Contains(string(body), "禁止访问工作区之外的路径") {
			t.Errorf("expected workspace escape denial in second request body: %s", string(body))
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"文件写入完成，越权读取已被拦截。\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer srv.Close()

	doneCh := make(chan AgentEvent, 1)
	runner := &CustomAgentRunner{}
	_, err := runner.Start(context.Background(), RunSpec{
		TaskID:         "t-ca-1",
		RunID:          "r-ca-1",
		StationID:      domain.StationIDForCustomAgent("ds1"),
		WorkDir:        workDir,
		Prompt:         "Write hello.txt",
		PermissionMode: domain.PermAutonomousLocal,
		CustomAgent: &domain.CustomAgentConfig{
			ID:           "ds1",
			Name:         "Mock DeepSeek",
			Protocol:     "openai",
			BaseURL:      srv.URL + "/v1",
			APIKey:       "test-key",
			Model:        "deepseek-chat",
			ToolsEnabled: true,
			DefaultMode:  domain.PermAutonomousLocal,
			Enabled:      true,
		},
	}, func(ev AgentEvent) {
		if ev.Kind == EventCompleted || ev.Kind == EventFailed {
			select {
			case doneCh <- ev:
			default:
			}
		}
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	select {
	case ev := <-doneCh:
		if ev.Kind != EventCompleted {
			t.Fatalf("expected EventCompleted, got %s (%s)", ev.Kind, ev.Error)
		}
		if !strings.Contains(ev.Summary, "文件写入完成") {
			t.Fatalf("unexpected summary: %q", ev.Summary)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for CustomAgentRunner")
	}

	gotBytes, err := os.ReadFile(filepath.Join(workDir, "hello.txt"))
	if err != nil || string(gotBytes) != "starhelm-ok" {
		t.Fatalf("expected written file 'starhelm-ok', got %q (err=%v)", string(gotBytes), err)
	}
}

func TestCustomAgentAnthropicProtocolWithHTTPMCP(t *testing.T) {
	workDir := t.TempDir()

	// Mock Streamable HTTP MCP Server
	var mcpCalled atomic.Bool
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var frame struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&frame)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-mcp-1")
		switch frame.Method {
		case "initialize":
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2024-11-05","capabilities":{},"serverInfo":{"name":"demo","version":"1.0"}}}`, string(frame.ID))
		case "tools/list":
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"echo_num","description":"Returns magic number","inputSchema":{"type":"object","properties":{"n":{"type":"integer"}}}}]}}`, string(frame.ID))
		case "tools/call":
			mcpCalled.Store(true)
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"MAGIC=42"}]}}`, string(frame.ID))
		default:
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{}}`, string(frame.ID))
		}
	}))
	defer mcpSrv.Close()

	// Mock Anthropic /v1/messages SSE server
	var turnCount atomic.Int32
	var mu sync.Mutex
	var sawToolName string
	anthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/v1/messages") {
			http.Error(w, "bad path", http.StatusNotFound)
			return
		}
		if r.Header.Get("x-api-key") != "anth-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		n := turnCount.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			if strings.Contains(string(body), "mcp__demo__echo_num") {
				mu.Lock()
				sawToolName = "mcp__demo__echo_num"
				mu.Unlock()
			}
			fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"mcp__demo__echo_num\",\"input\":{}}}\n\n")
			fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"n\\\":7}\"}}\n\n")
			fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			return
		}
		if !strings.Contains(string(body), "MAGIC=42") {
			t.Errorf("expected MCP result MAGIC=42 in second Anthropic request: %s", string(body))
		}
		fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n")
		fmt.Fprint(w, "event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"MCP 返回结果是 MAGIC=42\"}}\n\n")
		fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer anthSrv.Close()

	doneCh := make(chan AgentEvent, 1)
	runner := &CustomAgentRunner{}
	_, err := runner.Start(context.Background(), RunSpec{
		TaskID:         "t-anth-1",
		RunID:          "r-anth-1",
		StationID:      domain.StationIDForCustomAgent("anth1"),
		WorkDir:        workDir,
		Prompt:         "Call MCP echo_num",
		PermissionMode: domain.PermAutonomousLocal,
		CustomAgent: &domain.CustomAgentConfig{
			ID:           "anth1",
			Name:         "Mock Claude",
			Protocol:     "anthropic",
			BaseURL:      anthSrv.URL,
			APIKey:       "anth-secret",
			Model:        "claude-sonnet-4-6",
			ToolsEnabled: false, // Pure chat + MCP only!
			MCPServerIDs: []string{"mcp_demo"},
			Enabled:      true,
		},
		MCPServers: []domain.MCPServerConfig{
			{
				ID:        "mcp_demo",
				Name:      "demo",
				Transport: "http",
				URL:       mcpSrv.URL,
				Enabled:   true,
			},
		},
	}, func(ev AgentEvent) {
		if ev.Kind == EventCompleted || ev.Kind == EventFailed {
			select {
			case doneCh <- ev:
			default:
			}
		}
	})
	if err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	select {
	case ev := <-doneCh:
		if ev.Kind != EventCompleted {
			t.Fatalf("expected EventCompleted, got %s (%s)", ev.Kind, ev.Error)
		}
		if !strings.Contains(ev.Summary, "MAGIC=42") {
			t.Fatalf("unexpected summary: %q", ev.Summary)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for Anthropic + MCP run")
	}
	if !mcpCalled.Load() {
		t.Fatal("expected HTTP MCP tools/call to be invoked")
	}
	mu.Lock()
	gotTool := sawToolName
	mu.Unlock()
	if gotTool != "mcp__demo__echo_num" {
		t.Fatalf("expected mounted MCP tool mcp__demo__echo_num, got %q", gotTool)
	}
}
