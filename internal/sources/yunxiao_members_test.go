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

func TestYunxiaoFetchProjectMembersUsesProjectOpenAPIAndSortsProjectFirst(t *testing.T) {
	openAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/oapi/v1/projex/organizations/org_1/projects/proj_1/members":
			// Duplicate userId with multiple project roles (mirrors real Yunxiao API response).
			_, _ = w.Write([]byte(`[
				{"userId":"64ace50086937ebe0cd3a7ae","userName":"曾篪","roleName":"管理员"},
				{"userId":"6a7ac6bddfcb465c20a097bb","userName":"冯彰显","roleName":"参与人"},
				{"userId":"6a7ac6bddfcb465c20a097bb","userName":"冯彰显","roleName":"开发"}
			]`))
		case "/oapi/v1/platform/organizations/org_1/members":
			_, _ = w.Write([]byte(`[
				{"userId":"64ace50086937ebe0cd3a7ae","name":"曾篪"},
				{"userId":"6a7ac6bddfcb465c20a097bb","name":"冯彰显"},
				{"userId":"6b9999999999999999999999","name":"全公司某同事A"},
				{"userId":"6b8888888888888888888888","name":"全公司某同事B"}
			]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer openAPI.Close()

	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess_yx_proj_members")
		if method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{"protocolVersion": "2025-03-26"}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      rpc["id"],
			"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": `[{"assignedTo":{"id":"6a1111111111111111111111","name":"欧阳文"}}]`}}},
		})
	}))
	defer mcpSrv.Close()

	adapter := &YunxiaoAdapter{openAPIBaseURL: openAPI.URL}
	cfg := domain.DefaultSettings()
	cfg.YunxiaoEndpoint = mcpSrv.URL
	cfg.YunxiaoToken = "test-pat"

	members := adapter.fetchProjectMembers(context.Background(), cfg, "org_1", "proj_1")
	if len(members) != 5 {
		t.Fatalf("expected 5 deduplicated members (3 project + 2 org-only), got %d: %+v", len(members), members)
	}
	projCount := 0
	seenOrgOnly := false
	for _, m := range members {
		if m.Role == "组织成员" {
			seenOrgOnly = true
		} else {
			if seenOrgOnly {
				t.Fatalf("expected all project members before org-only members, got %+v", members)
			}
			projCount++
		}
	}
	if projCount != 3 {
		t.Fatalf("expected 3 project members (曾篪, 冯彰显, 欧阳文), got %d: %+v", projCount, members)
	}
}
