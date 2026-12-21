package sources

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"starhelm/internal/domain"
)

type wave45DidaCommentCall struct {
	Name string
	Args map[string]any
}

func newWave45MockDidaCommentServer(
	t *testing.T,
	existingComments []map[string]any,
	addReturnID string,
) (*httptest.Server, *sync.Mutex, *[]wave45DidaCommentCall) {
	t.Helper()
	var mu sync.Mutex
	var calls []wave45DidaCommentCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		if method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"protocolVersion": "2024-11-05"},
			})
			return
		}
		if method == "tools/call" {
			params, _ := rpc["params"].(map[string]any)
			name, _ := params["name"].(string)
			args, _ := params["arguments"].(map[string]any)
			mu.Lock()
			calls = append(calls, wave45DidaCommentCall{Name: name, Args: args})
			mu.Unlock()

			var payload any = map[string]any{}
			switch name {
			case "get_comment":
				payload = existingComments
			case "add_comment":
				payload = map[string]any{
					"id":    addReturnID,
					"title": args["title"],
				}
			case "delete_comment":
				payload = map[string]any{"ok": true}
			}
			b, _ := json.Marshal(payload)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": string(b)}}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{}})
	}))
	t.Cleanup(srv.Close)
	return srv, &mu, &calls
}

func TestWave45DidaUpdateCommentSkipsDedupAndDeletesOldAfterAdd(t *testing.T) {
	existing := "【进展】已完成登录接口联调并补充核心单元测试用例"
	edited := "【进展】已完成登录接口联调并补充核心单元测试用例及边界校验"
	if sim := DingTalkNoteSimilarity(existing, edited); sim < 0.72 {
		t.Fatalf("test fixture must have similarity >= 0.72, got %.3f", sim)
	}

	srv, mu, calls := newWave45MockDidaCommentServer(t, []map[string]any{
		{"id": "old_comment_1", "title": existing},
	}, "new_comment_99")

	adapter := &DidaAdapter{}
	cfg := domain.DefaultSettings()
	cfg.DidaEndpoint = srv.URL
	cfg.DidaToken = "test-token"

	task := domain.Task{
		ID:              "tsk_dd_1",
		Source:          domain.SourceDingTalkDida,
		SourceProjectID: "proj_dd",
		ExternalID:      "dida_tsk_1",
	}

	updated, synced, warn, err := adapter.UpdateComment(context.Background(), cfg, task, "old_comment_1", edited)
	if err != nil {
		t.Fatalf("UpdateComment failed: %v", err)
	}
	if !synced || warn != "" {
		t.Fatalf("expected synced=true warn='', got synced=%v warn=%q", synced, warn)
	}
	if updated.ID != "new_comment_99" || strings.HasPrefix(updated.ID, "dida_dup_") {
		t.Fatalf("expected newly created comment ID new_comment_99, got %q", updated.ID)
	}
	if !updated.Edited {
		t.Fatalf("expected updated.Edited=true")
	}

	mu.Lock()
	gotCalls := append([]wave45DidaCommentCall(nil), (*calls)...)
	mu.Unlock()

	if len(gotCalls) != 2 {
		t.Fatalf("expected exactly 2 tool calls [add_comment, delete_comment], got %d: %+v", len(gotCalls), gotCalls)
	}
	if gotCalls[0].Name != "add_comment" {
		t.Fatalf("expected first call to be add_comment, got %q", gotCalls[0].Name)
	}
	if gotCalls[1].Name != "delete_comment" {
		t.Fatalf("expected second call to be delete_comment, got %q", gotCalls[1].Name)
	}
	if gotID, _ := gotCalls[1].Args["id"].(string); gotID != "old_comment_1" {
		t.Fatalf("expected delete_comment id=old_comment_1, got %q", gotID)
	}

	// Verify regular AddComment still performs cross-device similarity dedup for 【进展】 on dingtalk_dida.
	mu.Lock()
	*calls = nil
	mu.Unlock()

	dupComment, err := adapter.AddComment(context.Background(), cfg, task, edited)
	if err != nil {
		t.Fatalf("AddComment failed: %v", err)
	}
	if !strings.HasPrefix(dupComment.ID, "dida_dup_") {
		t.Fatalf("expected AddComment to dedup and return dida_dup_* ID, got %q", dupComment.ID)
	}
	mu.Lock()
	addCalls := append([]wave45DidaCommentCall(nil), (*calls)...)
	mu.Unlock()
	if len(addCalls) != 1 || addCalls[0].Name != "get_comment" {
		t.Fatalf("expected AddComment dedup to only call get_comment, got %+v", addCalls)
	}
}

func TestWave45DidaUpdateCommentGuardsAgainstDupIDWithoutDeletingOld(t *testing.T) {
	srv, mu, calls := newWave45MockDidaCommentServer(t, nil, "dida_dup_unexpected")

	adapter := &DidaAdapter{}
	cfg := domain.DefaultSettings()
	cfg.DidaEndpoint = srv.URL
	cfg.DidaToken = "test-token"

	task := domain.Task{
		ID:              "tsk_dd_2",
		Source:          domain.SourceDingTalkDida,
		SourceProjectID: "proj_dd",
		ExternalID:      "dida_tsk_2",
	}

	_, synced, _, err := adapter.UpdateComment(context.Background(), cfg, task, "old_comment_2", "【完成】已完成全部回归测试")
	if err == nil {
		t.Fatalf("expected UpdateComment to fail when created ID has dida_dup_ prefix")
	}
	if synced {
		t.Fatalf("expected synced=false on defensive guard failure")
	}

	mu.Lock()
	gotCalls := append([]wave45DidaCommentCall(nil), (*calls)...)
	mu.Unlock()
	for _, c := range gotCalls {
		if c.Name == "delete_comment" {
			t.Fatalf("delete_comment must NEVER be called when replacement ID is dida_dup_*; calls=%+v", gotCalls)
		}
	}
}
