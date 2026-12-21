package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
)

type wave40OpenAIReqMsg struct {
	Role       string `json:"role"`
	Content    string `json:"content"`
	ToolCallID string `json:"tool_call_id"`
	ToolCalls  []struct {
		ID string `json:"id"`
	} `json:"tool_calls"`
}

type wave40OpenAIReq struct {
	Messages []wave40OpenAIReqMsg `json:"messages"`
}

func assertBalancedOpenAIMessages(t *testing.T, msgs []wave40OpenAIReqMsg) {
	t.Helper()
	if len(msgs) == 0 {
		t.Fatalf("expected non-empty LLM messages")
	}

	idx := 0
	if msgs[0].Role == "system" {
		idx = 1
	}
	if idx >= len(msgs) {
		t.Fatalf("expected at least one non-system message, got %+v", msgs)
	}
	if msgs[len(msgs)-1].Role != "user" {
		t.Fatalf("expected final message role=user, got %q in %+v", msgs[len(msgs)-1].Role, msgs)
	}

	prevRole := ""
	for i := idx; i < len(msgs); i++ {
		m := msgs[i]
		if m.Role == "user" && prevRole == "user" {
			t.Fatalf("adjacent user->user detected at index %d: %+v", i, msgs)
		}
		if m.Role == "user" && prevRole == "tool" {
			t.Fatalf("unbalanced tool->user detected at index %d: %+v", i, msgs)
		}
		if m.Role == "tool" {
			t.Fatalf("orphaned tool message at index %d without preceding assistant tool_calls: %+v", i, msgs)
		}
		if m.Role == "assistant" && len(m.ToolCalls) > 0 {
			expected := make(map[string]bool, len(m.ToolCalls))
			for _, tc := range m.ToolCalls {
				expected[tc.ID] = false
			}
			j := i + 1
			for j < len(msgs) && msgs[j].Role == "tool" {
				if _, ok := expected[msgs[j].ToolCallID]; !ok {
					t.Fatalf("unexpected tool_call_id %q at index %d: %+v", msgs[j].ToolCallID, j, msgs)
				}
				expected[msgs[j].ToolCallID] = true
				j++
			}
			for id, seen := range expected {
				if !seen {
					t.Fatalf("orphaned tool_call %q at assistant index %d: %+v", id, i, msgs)
				}
			}
			if j >= len(msgs) || msgs[j].Role == "user" {
				t.Fatalf("tool_calls block at index %d not followed by assistant continuation: %+v", i, msgs)
			}
			i = j - 1
			prevRole = "tool"
			continue
		}
		prevRole = m.Role
	}
}

func TestWave40CustomRunnerSendInputImmediatePreemptMidLLM(t *testing.T) {
	req1Started := make(chan struct{})
	req1Canceled := make(chan struct{})
	testDone := make(chan struct{})
	defer close(testDone)

	var (
		mu       sync.Mutex
		reqCount int
		req2Msgs []wave40OpenAIReqMsg
	)

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body wave40OpenAIReq
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		reqCount++
		n := reqCount
		mu.Unlock()

		if n == 1 {
			close(req1Started)
			select {
			case <-r.Context().Done():
				close(req1Canceled)
			case <-testDone:
			}
			return
		}

		mu.Lock()
		req2Msgs = append([]wave40OpenAIReqMsg(nil), body.Messages...)
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"handled-mid-llm-preempt"}}]}`))
	}))
	defer llmSrv.Close()

	// Pre-seed a prior completed turn so we verify prior balanced turns survive while only the preempted user turn is trimmed.
	resumeSID := "ca_w40_mid_llm_" + fmt.Sprintf("%d", time.Now().UnixNano())
	saveCustomHistory(resumeSID, []llmMessage{
		{Role: "user", Content: "prior-completed-user"},
		{Role: "assistant", Content: "prior-completed-assistant"},
	})
	defer func() {
		customHistoryMu.Lock()
		delete(customHistoryCache, resumeSID)
		customHistoryMu.Unlock()
	}()

	completedCh := make(chan AgentEvent, 1)
	failedCh := make(chan AgentEvent, 1)

	runner := &CustomAgentRunner{}
	sess, err := runner.Start(context.Background(), RunSpec{
		TaskID:          "tsk_w40_mid_llm",
		RunID:           "run_w40_mid_llm",
		WorkDir:         t.TempDir(),
		Prompt:          "first-turn-prompt",
		ResumeSessionID: resumeSID,
		ResumePrompt:    "first-turn-prompt",
		CustomAgent: &domain.CustomAgentConfig{
			ID:       "w40_llm",
			Name:     "W40 LLM",
			Protocol: "openai",
			BaseURL:  llmSrv.URL,
			Model:    "mock-model",
		},
	}, func(ev AgentEvent) {
		switch ev.Kind {
		case EventCompleted:
			select {
			case completedCh <- ev:
			default:
			}
		case EventFailed:
			select {
			case failedCh <- ev:
			default:
			}
		}
	})
	if err != nil {
		t.Fatalf("runner.Start failed: %v", err)
	}
	defer func() { _ = sess.Abort() }()

	select {
	case <-req1Started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for first LLM request to start")
	}

	imm, ok := sess.(ImmediateInputHandle)
	if !ok {
		t.Fatalf("expected session to implement ImmediateInputHandle, got %T", sess)
	}
	t0 := time.Now()
	if err := imm.SendInputImmediate(context.Background(), "urgent-override-prompt"); err != nil {
		t.Fatalf("SendInputImmediate failed: %v", err)
	}

	select {
	case <-req1Canceled:
		if elapsed := time.Since(t0); elapsed >= 300*time.Millisecond {
			t.Fatalf("in-flight LLM request took too long to cancel: %v", elapsed)
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("in-flight LLM request was not canceled within 300ms")
	}

	select {
	case ev := <-completedCh:
		if ev.Summary != "handled-mid-llm-preempt" {
			t.Fatalf("unexpected completion summary: %q", ev.Summary)
		}
	case ev := <-failedCh:
		t.Fatalf("unexpected EventFailed: %s", ev.Error)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for preempted urgent turn to complete")
	}

	mu.Lock()
	gotMsgs := append([]wave40OpenAIReqMsg(nil), req2Msgs...)
	mu.Unlock()

	assertBalancedOpenAIMessages(t, gotMsgs)
	for _, m := range gotMsgs {
		if m.Content == "first-turn-prompt" {
			t.Fatalf("preempted user message should have been trimmed, got messages: %+v", gotMsgs)
		}
	}
	if len(gotMsgs) != 4 || gotMsgs[1].Content != "prior-completed-user" || gotMsgs[2].Content != "prior-completed-assistant" || gotMsgs[3].Content != "urgent-override-prompt" {
		t.Fatalf("expected [system, prior-user, prior-assistant, urgent-user], got %+v", gotMsgs)
	}
}

func TestWave40CustomRunnerSendInputImmediatePreemptMidToolBatch(t *testing.T) {
	tc1Done := make(chan struct{})
	tc2Started := make(chan struct{})
	tc2Canceled := make(chan struct{})
	testDone := make(chan struct{})
	defer close(testDone)

	// Mock Streamable HTTP MCP server exposing fast_tool (tc1) and slow_tool (tc2).
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2024-11-05","capabilities":{},"serverInfo":{"name":"mock","version":"1.0"}}}`, string(req.ID))
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"fast_tool","description":"fast","inputSchema":{"type":"object"}},{"name":"slow_tool","description":"slow","inputSchema":{"type":"object"}}]}}`, string(req.ID))
		case "tools/call":
			if req.Params.Name == "fast_tool" {
				select {
				case <-tc1Done:
				default:
					close(tc1Done)
				}
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"content":[{"type":"text","text":"tc1-result"}]}}`, string(req.ID))
				return
			}
			if req.Params.Name == "slow_tool" {
				select {
				case <-tc2Started:
				default:
					close(tc2Started)
				}
				select {
				case <-r.Context().Done():
					select {
					case <-tc2Canceled:
					default:
						close(tc2Canceled)
					}
				case <-testDone:
				}
				return
			}
			http.Error(w, "unknown tool", http.StatusBadRequest)
		default:
			http.Error(w, "unknown method", http.StatusBadRequest)
		}
	}))
	defer mcpSrv.Close()

	var (
		mu       sync.Mutex
		reqCount int
		req2Msgs []wave40OpenAIReqMsg
	)
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body wave40OpenAIReq
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		reqCount++
		n := reqCount
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_, _ = w.Write([]byte(`{
				"choices":[{
					"message":{
						"role":"assistant",
						"content":"",
						"tool_calls":[
							{"id":"call_tc1","type":"function","function":{"name":"mcp__mock__fast_tool","arguments":"{}"}},
							{"id":"call_tc2","type":"function","function":{"name":"mcp__mock__slow_tool","arguments":"{}"}}
						]
					}
				}]
			}`))
			return
		}

		mu.Lock()
		req2Msgs = append([]wave40OpenAIReqMsg(nil), body.Messages...)
		mu.Unlock()
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"handled-mid-tool-preempt"}}]}`))
	}))
	defer llmSrv.Close()

	completedCh := make(chan AgentEvent, 1)
	failedCh := make(chan AgentEvent, 1)

	runner := &CustomAgentRunner{}
	sess, err := runner.Start(context.Background(), RunSpec{
		TaskID:         "tsk_w40_mid_tool",
		RunID:          "run_w40_mid_tool",
		WorkDir:        t.TempDir(),
		Prompt:         "run-two-tools",
		PermissionMode: domain.PermAutonomousLocal,
		CustomAgent: &domain.CustomAgentConfig{
			ID:          "w40_tool",
			Name:        "W40 Tool",
			Protocol:    "openai",
			BaseURL:     llmSrv.URL,
			Model:       "mock-model",
			DefaultMode: domain.PermAutonomousLocal,
		},
		MCPServers: []domain.MCPServerConfig{
			{
				ID:        "srv_mock",
				Name:      "mock",
				Transport: "http",
				URL:       mcpSrv.URL,
				Enabled:   true,
			},
		},
	}, func(ev AgentEvent) {
		switch ev.Kind {
		case EventCompleted:
			select {
			case completedCh <- ev:
			default:
			}
		case EventFailed:
			select {
			case failedCh <- ev:
			default:
			}
		}
	})
	if err != nil {
		t.Fatalf("runner.Start failed: %v", err)
	}
	defer func() { _ = sess.Abort() }()

	select {
	case <-tc1Done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for tc1 to finish")
	}
	select {
	case <-tc2Started:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for tc2 to start")
	}

	imm, ok := sess.(ImmediateInputHandle)
	if !ok {
		t.Fatalf("expected session to implement ImmediateInputHandle, got %T", sess)
	}
	t0 := time.Now()
	if err := imm.SendInputImmediate(context.Background(), "urgent-after-tool-preempt"); err != nil {
		t.Fatalf("SendInputImmediate failed: %v", err)
	}

	select {
	case <-tc2Canceled:
		if elapsed := time.Since(t0); elapsed >= 300*time.Millisecond {
			t.Fatalf("in-flight tc2 tool call took too long to cancel via turnCtx: %v", elapsed)
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("in-flight tc2 tool call was not canceled within 300ms via turnCtx")
	}

	select {
	case ev := <-completedCh:
		if ev.Summary != "handled-mid-tool-preempt" {
			t.Fatalf("unexpected completion summary: %q", ev.Summary)
		}
	case ev := <-failedCh:
		t.Fatalf("unexpected EventFailed: %s", ev.Error)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for post-preempt urgent turn to complete")
	}

	mu.Lock()
	gotMsgs := append([]wave40OpenAIReqMsg(nil), req2Msgs...)
	mu.Unlock()

	assertBalancedOpenAIMessages(t, gotMsgs)
	for _, m := range gotMsgs {
		if m.Role == "tool" || len(m.ToolCalls) > 0 || m.Content == "run-two-tools" {
			t.Fatalf("incomplete tool batch or preempted user prompt leaked into next LLM request: %+v", gotMsgs)
		}
	}
	if gotMsgs[len(gotMsgs)-1].Content != "urgent-after-tool-preempt" {
		t.Fatalf("expected final user message to be urgent prompt, got %+v", gotMsgs)
	}
}

func TestWave40CustomRunnerWaitForToolApprovalCancelsOnTurnCtx(t *testing.T) {
	sessCtx, sessCancel := context.WithCancel(context.Background())
	defer sessCancel()

	cpSeen := make(chan struct{}, 1)
	cpCleared := make(chan struct{}, 1)
	s := &customAgentSession{
		spec:   RunSpec{TaskID: "tsk_w40_cp", RunID: "run_w40_cp"},
		ctx:    sessCtx,
		cancel: sessCancel,
		emit: func(ev AgentEvent) {
			if ev.Kind == EventCheckpoint {
				select {
				case cpSeen <- struct{}{}:
				default:
				}
			}
			if ev.Kind == EventCheckpointCleared {
				select {
				case cpCleared <- struct{}{}:
				default:
				}
			}
		},
	}

	turnCtx, turnCancel := context.WithCancel(sessCtx)
	doneCh := make(chan bool, 1)
	go func() {
		doneCh <- s.waitForToolApproval(turnCtx, "write_file foo.go", "write_file foo.go", false, "")
	}()

	select {
	case <-cpSeen:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for checkpoint event")
	}

	t0 := time.Now()
	turnCancel()

	select {
	case approved := <-doneCh:
		if approved {
			t.Fatal("expected waitForToolApproval to return false on turnCtx cancel")
		}
		if elapsed := time.Since(t0); elapsed >= 300*time.Millisecond {
			t.Fatalf("waitForToolApproval took too long to exit on turnCtx cancel: %v", elapsed)
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("waitForToolApproval did not exit within 300ms on turnCtx cancel")
	}

	select {
	case <-cpCleared:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("expected EventCheckpointCleared when turnCtx cancels active approval")
	}
}

func TestWave40HTTPMCPClientKeepAliveSSEReturnsImmediately(t *testing.T) {
	releaseSrv := make(chan struct{})
	defer close(releaseSrv)
	var handlerReturned atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer handlerReturned.Store(true)
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"ok\":true,\"fast\":true}}\n\n")
		flusher.Flush()

		// Intentionally keep SSE connection open until client closes or test finishes.
		select {
		case <-r.Context().Done():
		case <-releaseSrv:
		}
	}))
	defer srv.Close()

	cli, err := newHTTPMCPClient(domain.MCPServerConfig{
		Name:      "sse_keepalive",
		Transport: "http",
		URL:       srv.URL,
	})
	if err != nil {
		t.Fatalf("newHTTPMCPClient failed: %v", err)
	}
	defer func() { _ = cli.Close() }()

	if cli.cli.Timeout != 0 {
		t.Fatalf("expected http.Client Timeout=0 (rely on caller ctx), got %v", cli.cli.Timeout)
	}
	tr, ok := cli.cli.Transport.(*http.Transport)
	if !ok || tr == nil {
		t.Fatalf("expected *http.Transport, got %T", cli.cli.Transport)
	}
	if tr.ResponseHeaderTimeout != 30*time.Second || tr.IdleConnTimeout != 30*time.Second {
		t.Fatalf("unexpected transport timeouts: ResponseHeaderTimeout=%v IdleConnTimeout=%v", tr.ResponseHeaderTimeout, tr.IdleConnTimeout)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	t0 := time.Now()
	res, err := cli.call(ctx, "tools/call", map[string]any{"name": "ping"})
	elapsed := time.Since(t0)
	if err != nil {
		t.Fatalf("cli.call failed: %v", err)
	}
	if elapsed >= 300*time.Millisecond {
		t.Fatalf("keep-alive SSE call took %v, expected immediate return <300ms", elapsed)
	}
	var parsed struct {
		OK   bool `json:"ok"`
		Fast bool `json:"fast"`
	}
	if err := json.Unmarshal(res, &parsed); err != nil || !parsed.OK || !parsed.Fast {
		t.Fatalf("unexpected result payload: %s (err=%v)", string(res), err)
	}
	if err := cli.Close(); err != nil {
		t.Fatalf("Close returned error: %v", err)
	}
}

func TestWave40HTTPMCPClientSSEMultilineNotificationsAndMismatchedID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.WriteHeader(http.StatusOK)

		// Include UTF-8 BOM, comment, notifications/progress, server-initiated request with same ID,
		// mismatched ID response, and finally a multi-line data: JSON frame for id=1.
		stream := strings.Join([]string{
			"\uFEFF: heartbeat comment",
			"event: message",
			`data: {"jsonrpc":"2.0","method":"notifications/progress","params":{"progress":10,"total":100}}`,
			"",
			"event: message",
			`data: {"jsonrpc":"2.0","id":1,"method":"sampling/createMessage","params":{"messages":[]}}`,
			"",
			"event: message",
			`data: {"jsonrpc":"2.0","id":999,"result":{"wrong":true}}`,
			"",
			"event: message",
			"data: {",
			`data:   "jsonrpc": "2.0",`,
			`data:   "id": 1,`,
			`data:   "result": {`,
			`data:     "answer": "exact-match",`,
			`data:     "lines": 5`,
			"data:   }",
			"data: }",
			"",
			"",
		}, "\n")
		_, _ = w.Write([]byte(stream))
	}))
	defer srv.Close()

	cli, err := newHTTPMCPClient(domain.MCPServerConfig{
		Name:      "sse_multiline",
		Transport: "http",
		URL:       srv.URL,
	})
	if err != nil {
		t.Fatalf("newHTTPMCPClient failed: %v", err)
	}
	defer func() { _ = cli.Close() }()

	res, err := cli.call(context.Background(), "tools/call", map[string]any{"name": "multi"})
	if err != nil {
		t.Fatalf("cli.call failed: %v", err)
	}
	var parsed struct {
		Answer string `json:"answer"`
		Lines  int    `json:"lines"`
	}
	if err := json.Unmarshal(res, &parsed); err != nil {
		t.Fatalf("unmarshal result failed: %v (raw=%s)", err, string(res))
	}
	if parsed.Answer != "exact-match" || parsed.Lines != 5 {
		t.Fatalf("unexpected parsed result: %+v (raw=%s)", parsed, string(res))
	}
}

func TestWave40HTTPMCPClientSSEOversizedFailsCleanly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		chunk := "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/progress\",\"params\":{\"pad\":\"" + strings.Repeat("A", 4000) + "\"}}\n\n"
		total := 0
		for total <= maxAgentMCPSSEBytes+256*1024 {
			n, err := w.Write([]byte(chunk))
			if err != nil {
				return
			}
			total += n
		}
	}))
	defer srv.Close()

	cli, err := newHTTPMCPClient(domain.MCPServerConfig{
		Name:      "sse_oversize",
		Transport: "http",
		URL:       srv.URL,
	})
	if err != nil {
		t.Fatalf("newHTTPMCPClient failed: %v", err)
	}
	defer func() { _ = cli.Close() }()

	_, err = cli.call(context.Background(), "tools/call", map[string]any{"name": "huge"})
	if err == nil {
		t.Fatal("expected size-cap error for >8 MiB SSE stream, got nil")
	}
	if !errors.Is(err, errAgentMCPSSELimitExceeded) {
		t.Fatalf("expected errAgentMCPSSELimitExceeded, got: %v", err)
	}
}
