package sources

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"starhelm/internal/domain"
)

func TestWave13YunxiaoCloseRemoteTaskTransitionsBeforeComment(t *testing.T) {
	t.Run("success_updates_status_before_posting_comment", func(t *testing.T) {
		var (
			mu    sync.Mutex
			calls []string
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var rpc map[string]any
			_ = json.NewDecoder(r.Body).Decode(&rpc)
			method, _ := rpc["method"].(string)
			w.Header().Set("Content-Type", "application/json")
			if method == "initialize" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc["id"],
					"result":  map[string]any{"protocolVersion": "2025-03-26"},
				})
				return
			}
			if method == "tools/call" {
				params, _ := rpc["params"].(map[string]any)
				name, _ := params["name"].(string)
				mu.Lock()
				calls = append(calls, name)
				mu.Unlock()
				text := `{"ok":true}`
				if name == "get_work_item" || name == "yunxiao__get_work_item" {
					text = `{"id":"YX-901","status":{"id":"100001","name":"处理中"}}`
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc["id"],
					"result": map[string]any{
						"content": []map[string]any{{"type": "text", "text": text}},
					},
				})
				return
			}
			w.WriteHeader(http.StatusAccepted)
		}))
		defer srv.Close()

		cfg := domain.DefaultSettings()
		cfg.YunxiaoEndpoint = srv.URL
		cfg.YunxiaoToken = "tok_wave13_order_ok"

		ad := &YunxiaoAdapter{}
		task := domain.Task{
			ID:             "tsk_yx_order_1",
			Source:         domain.SourceYunxiao,
			SourceOrgID:    "org-1",
			ExternalID:     "YX-901",
			Title:          "验收顺序测试",
			SourceStatusID: "100001",
			SourceStatus:   "处理中",
		}
		sid, sname, err := ad.CloseRemoteTask(context.Background(), cfg, task, "已完成并通过验证", "100014", "已完成")
		if err != nil {
			t.Fatalf("CloseRemoteTask failed: %v", err)
		}
		if sid != "100014" || sname != "已完成" {
			t.Fatalf("unexpected resolved status: %q / %q", sid, sname)
		}

		updateIdx, commentIdx := -1, -1
		for i, c := range calls {
			if (c == "update_work_item" || c == "yunxiao__update_work_item") && updateIdx == -1 {
				updateIdx = i
			}
			if (c == "create_work_item_comment" || c == "yunxiao__create_work_item_comment") && commentIdx == -1 {
				commentIdx = i
			}
		}
		if updateIdx == -1 || commentIdx == -1 {
			t.Fatalf("expected both update and comment calls, got %v", calls)
		}
		if updateIdx > commentIdx {
			t.Fatalf("expected update_work_item BEFORE create_work_item_comment, got order %v", calls)
		}
	})

	t.Run("rejected_status_transition_skips_comment", func(t *testing.T) {
		var (
			mu           sync.Mutex
			commentCalls int
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var rpc map[string]any
			_ = json.NewDecoder(r.Body).Decode(&rpc)
			method, _ := rpc["method"].(string)
			w.Header().Set("Content-Type", "application/json")
			if method == "initialize" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc["id"],
					"result":  map[string]any{"protocolVersion": "2025-03-26"},
				})
				return
			}
			if method == "tools/call" {
				params, _ := rpc["params"].(map[string]any)
				name, _ := params["name"].(string)
				if name == "create_work_item_comment" || name == "yunxiao__create_work_item_comment" {
					mu.Lock()
					commentCalls++
					mu.Unlock()
				}
				if name == "update_work_item" || name == "yunxiao__update_work_item" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      rpc["id"],
						"result": map[string]any{
							"isError": true,
							"content": []map[string]any{{"type": "text", "text": "工作流校验失败：不允许直接跳转到已完成"}},
						},
					})
					return
				}
				text := `{"ok":true}`
				if name == "get_work_item" || name == "yunxiao__get_work_item" {
					text = `{"id":"YX-902","status":{"id":"100001","name":"处理中"}}`
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc["id"],
					"result": map[string]any{
						"content": []map[string]any{{"type": "text", "text": text}},
					},
				})
				return
			}
			w.WriteHeader(http.StatusAccepted)
		}))
		defer srv.Close()

		cfg := domain.DefaultSettings()
		cfg.YunxiaoEndpoint = srv.URL
		cfg.YunxiaoToken = "tok_wave13_order_fail"

		ad := &YunxiaoAdapter{}
		task := domain.Task{
			ID:             "tsk_yx_order_2",
			Source:         domain.SourceYunxiao,
			SourceOrgID:    "org-1",
			ExternalID:     "YX-902",
			Title:          "流转拒绝不发评论",
			SourceStatusID: "100001",
			SourceStatus:   "处理中",
		}
		_, _, err := ad.CloseRemoteTask(context.Background(), cfg, task, "这条评论不应被发出", "100014", "已完成")
		if err == nil {
			t.Fatalf("expected workflow transition failure to return error")
		}
		mu.Lock()
		gotComments := commentCalls
		mu.Unlock()
		if gotComments != 0 {
			t.Fatalf("expected 0 comment calls when status transition fails, got %d", gotComments)
		}
	})
}
