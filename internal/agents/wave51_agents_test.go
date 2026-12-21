package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestWave51_IsolationMagpieDidaAndDingTalkWriteTools(t *testing.T) {
	claudeSet := make(map[string]bool, len(DisallowedSourceWriteTools))
	for _, tool := range DisallowedSourceWriteTools {
		claudeSet[tool] = true
	}
	requiredClaude := []string{
		"mcp__dida365__complete_checklist_item",
		"mcp__dida365__move_task",
		"mcp__magpie__dida365__create_task",
		"mcp__magpie__dida365__update_task",
		"mcp__magpie__dida365__complete_task",
		"mcp__magpie__dida365__complete_checklist_item",
		"mcp__magpie__dida365__delete_task",
		"mcp__magpie__dida365__move_task",
		"mcp__magpie__dida365__add_comment",
		"mcp__magpie__dida365__delete_comment",
		"mcp__magpie__dida365__batch_add_tasks",
		"mcp__magpie__dida365__batch_update_tasks",
		"mcp__magpie__dida365__complete_tasks_in_project",
		"mcp__magpie__dingtalk__send_message",
		"mcp__magpie__dingtalk__reply_message",
	}
	for _, want := range requiredClaude {
		if !claudeSet[want] {
			t.Fatalf("DisallowedSourceWriteTools missing %q", want)
		}
	}

	agySet := make(map[string]bool, len(AgyDisallowedSourceMCP))
	for _, rule := range AgyDisallowedSourceMCP {
		agySet[rule] = true
	}
	requiredAgy := []string{
		"mcp(dida365/complete_checklist_item)",
		"mcp(dida365/move_task)",
		"mcp(magpie/dida365__create_task)",
		"mcp(magpie/dida365__update_task)",
		"mcp(magpie/dida365__complete_task)",
		"mcp(magpie/dida365__complete_checklist_item)",
		"mcp(magpie/dida365__delete_task)",
		"mcp(magpie/dida365__move_task)",
		"mcp(magpie/dida365__add_comment)",
		"mcp(magpie/dida365__delete_comment)",
		"mcp(magpie/dida365__batch_add_tasks)",
		"mcp(magpie/dida365__batch_update_tasks)",
		"mcp(magpie/dida365__complete_tasks_in_project)",
		"mcp(magpie/dingtalk__send_message)",
		"mcp(magpie/dingtalk__reply_message)",
	}
	for _, want := range requiredAgy {
		if !agySet[want] {
			t.Fatalf("AgyDisallowedSourceMCP missing %q", want)
		}
	}

	// Ensure read-only tools and broad magpie wildcards are NOT blocked.
	forbiddenClaude := []string{
		"mcp__magpie__dida365__get_task_by_id",
		"mcp__magpie__dida365__list_projects",
		"mcp__magpie__dida365__filter_tasks",
		"mcp__magpie__dida365__get_comment",
		"mcp__magpie__dingtalk__get_message",
	}
	for _, ro := range forbiddenClaude {
		if claudeSet[ro] {
			t.Fatalf("read-only tool %q must stay allowed in DisallowedSourceWriteTools", ro)
		}
	}
	forbiddenAgy := []string{
		"mcp(magpie/dida365__*)",
		"mcp(magpie/dingtalk__*)",
		"mcp(magpie/dida365__get_task_by_id)",
		"mcp(magpie/dida365__list_projects)",
		"mcp(magpie/dida365__filter_tasks)",
		"mcp(magpie/dingtalk__get_message)",
	}
	for _, ro := range forbiddenAgy {
		if agySet[ro] {
			t.Fatalf("read-only/wildcard rule %q must not be present in AgyDisallowedSourceMCP", ro)
		}
	}

	// Verify generated Antigravity hard_deny settings file includes the Magpie rules.
	settingsPath, err := EnsureAgySettingsConfig(t.TempDir(), domain.IsolationHardDeny, domain.PermAutonomousLocal)
	if err != nil {
		t.Fatalf("EnsureAgySettingsConfig: %v", err)
	}
	raw, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", settingsPath, err)
	}
	var parsed struct {
		Permissions struct {
			Deny []string `json:"deny"`
		} `json:"permissions"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("Unmarshal settings: %v", err)
	}
	denySet := make(map[string]bool, len(parsed.Permissions.Deny))
	for _, d := range parsed.Permissions.Deny {
		denySet[d] = true
	}
	for _, want := range requiredAgy {
		if !denySet[want] {
			t.Fatalf("generated agy hard_deny settings missing %q", want)
		}
	}
}

func TestWave51_CustomRunnerPreemptDuringMCPStartupMergesPrompts(t *testing.T) {
	mcpInitEntered := make(chan struct{})
	mcpRelease := make(chan struct{})
	var initOnce sync.Once

	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			initOnce.Do(func() { close(mcpInitEntered) })
			<-mcpRelease
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2024-11-05","capabilities":{},"serverInfo":{"name":"slow-mcp","version":"1.0"}}}`, string(req.ID))
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[]}}`, string(req.ID))
		}
	}))
	defer mcpSrv.Close()

	var llmMu sync.Mutex
	var llmCalls int
	var receivedUserMessages []string

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content any    `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		llmMu.Lock()
		llmCalls++
		for _, m := range body.Messages {
			if m.Role == "user" {
				if s, ok := m.Content.(string); ok {
					receivedUserMessages = append(receivedUserMessages, s)
				}
			}
		}
		llmMu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-wave51",
			"choices": []map[string]any{
				{
					"index": 0,
					"message": map[string]any{
						"role":    "assistant",
						"content": "已按合并后的完整指令完成处理。",
					},
					"finish_reason": "stop",
				},
			},
		})
	}))
	defer llmSrv.Close()

	doneCh := make(chan AgentEvent, 4)
	runner := &CustomAgentRunner{}
	sess, err := runner.Start(context.Background(), RunSpec{
		Prompt: "原任务：实现订单退款幂等校验",
		CustomAgent: &domain.CustomAgentConfig{
			ID:           "wave51-custom",
			Name:         "Wave51 Custom",
			Protocol:     "openai",
			BaseURL:      llmSrv.URL,
			APIKey:       "test-key",
			Model:        "mock-model",
			ToolsEnabled: false,
		},
		MCPServers: []domain.MCPServerConfig{
			{Name: "slow_mcp", Transport: "http", URL: mcpSrv.URL, Enabled: true},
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
		t.Fatalf("runner.Start: %v", err)
	}

	select {
	case <-mcpInitEntered:
	case <-time.After(5 * time.Second):
		close(mcpRelease)
		t.Fatal("timed out waiting for MCP initialize")
	}

	// Send immediate steer while MCP is still connecting (before turn 1 starts).
	cs, ok := sess.(*customAgentSession)
	if !ok {
		close(mcpRelease)
		t.Fatalf("expected *customAgentSession, got %T", sess)
	}
	if err := cs.SendInputImmediate(context.Background(), "补充：兼容历史订单免校验"); err != nil {
		close(mcpRelease)
		t.Fatalf("SendInputImmediate: %v", err)
	}
	close(mcpRelease)

	select {
	case ev := <-doneCh:
		if ev.Kind != EventCompleted {
			t.Fatalf("expected EventCompleted, got %s (err=%q)", ev.Kind, ev.Error)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for custom runner completion")
	}

	llmMu.Lock()
	defer llmMu.Unlock()
	if llmCalls != 1 {
		t.Fatalf("expected exactly 1 LLM call with merged prompt, got %d", llmCalls)
	}
	if len(receivedUserMessages) != 1 {
		t.Fatalf("expected 1 user message, got %d (%v)", len(receivedUserMessages), receivedUserMessages)
	}
	gotPrompt := receivedUserMessages[0]
	wantMerged := "原任务：实现订单退款幂等校验\n\n[补充/纠偏指令]\n补充：兼容历史订单免校验"
	if gotPrompt != wantMerged {
		t.Fatalf("merged prompt mismatch:\ngot:  %q\nwant: %q", gotPrompt, wantMerged)
	}
	if !strings.Contains(gotPrompt, "原任务：实现订单退款幂等校验") || !strings.Contains(gotPrompt, "补充：兼容历史订单免校验") {
		t.Fatalf("original or immediate prompt was lost: %q", gotPrompt)
	}
}
