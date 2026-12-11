package sources

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestYunxiaoFetchProjectMembersMergesCreateAndModified200(t *testing.T) {
	var toolCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess_yx_members_test")
		if method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{"protocolVersion": "2025-03-26"}})
			return
		}
		toolCalls.Add(1)
		time.Sleep(40 * time.Millisecond)
		params, _ := rpc["params"].(map[string]any)
		args, _ := params["arguments"].(map[string]any)
		if int(args["perPage"].(float64)) != 200 {
			t.Errorf("expected perPage=200, got %v", args["perPage"])
		}
		orderBy, _ := args["orderBy"].(string)
		var text string
		if orderBy == "gmtModified" {
			text = `[{"assignedTo":{"id":"u_me","name":"冯彰显"},"creator":{"id":"u_pm","name":"李婷婷"}}]`
		} else {
			text = `[{"assignedTo":{"id":"u_gyh","name":"郭奕晗"},"participants":[{"id":"u_zxf","name":"张新锋"}]}]`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      rpc["id"],
			"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": text}}},
		})
	}))
	defer srv.Close()

	adapter := &YunxiaoAdapter{}
	cfg := domain.DefaultSettings()
	cfg.YunxiaoEndpoint = srv.URL

	// Fire two concurrent cold-cache fetches (mirrors PrepareTaskSplit running FetchSplitContext + FetchTaskMeta together):
	// singleflight must deduplicate so total search_workitems calls == 2 (not 4!).
	var wg sync.WaitGroup
	var membersA, membersB []domain.TaskMemberOption
	wg.Add(2)
	go func() {
		defer wg.Done()
		membersA = adapter.fetchProjectMembers(context.Background(), cfg, "org_1", "proj_1")
	}()
	go func() {
		defer wg.Done()
		membersB = adapter.fetchProjectMembers(context.Background(), cfg, "org_1", "proj_1")
	}()
	wg.Wait()

	if toolCalls.Load() != 2 {
		t.Fatalf("expected singleflight to limit cold concurrent fetchProjectMembers to 2 calls (gmtCreate + gmtModified), got %d", toolCalls.Load())
	}
	for _, members := range [][]domain.TaskMemberOption{membersA, membersB} {
		got := map[string]string{}
		for _, m := range members {
			got[m.Name] = m.ID
		}
		for _, want := range []string{"冯彰显", "李婷婷", "郭奕晗", "张新锋"} {
			if got[want] == "" {
				t.Fatalf("expected member %q in merged list, got %+v", want, members)
			}
		}
	}
}
