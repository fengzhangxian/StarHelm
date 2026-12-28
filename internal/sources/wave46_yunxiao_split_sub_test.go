package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"starhelm/internal/domain"
)

func TestWave46ParseYunxiaoRelationSubTypes(t *testing.T) {
	realPayload := `[
		{
			"relationType": "ASSOCIATED",
			"workitemTypeList": [
				{"id": "wt_req_assoc", "name": "产品类需求", "categoryId": "Req", "systemDefault": true}
			]
		},
		{
			"relationType": "SUB",
			"workitemTypeList": [
				{"id": "wt_tech_opt", "name": "技术优化", "categoryId": "Task", "systemDefault": false},
				{"id": "wt_ops_task", "name": "运维支持", "categoryId": "Task", "systemDefault": false},
				{"id": "ba102e46bc6a8483d9b7f25c", "name": "任务", "categoryId": "Task", "systemDefault": true}
			]
		}
	]`
	got := parseYunxiaoRelationSubTypes(realPayload)
	if len(got) != 3 {
		t.Fatalf("expected 3 SUB workitem types, got %d: %+v", len(got), got)
	}
	if got[0].ID != "ba102e46bc6a8483d9b7f25c" || got[0].Name != "任务" || !got[0].SubCompatible || !got[0].SystemDefault || got[0].Category != "Task" {
		t.Fatalf("expected systemDefault 任务 first with SubCompatible=true, got %+v", got[0])
	}
	for _, wt := range got {
		if wt.ID == "wt_req_assoc" {
			t.Fatalf("non-SUB relationType group must be ignored, got %+v", got)
		}
		if !wt.SubCompatible {
			t.Fatalf("expected SubCompatible=true on all parsed SUB types, got %+v", wt)
		}
	}

	// Legacy mock wrapped format must still be supported.
	legacyPayload := `{"workitemTypes":[{"id":"wt_legacy_custom","name":"自定义任务","categoryId":"Task"},{"id":"wt_legacy_task","name":"任务","categoryId":"Task"}]}`
	legacy := parseYunxiaoRelationSubTypes(legacyPayload)
	if len(legacy) != 2 {
		t.Fatalf("expected 2 legacy SUB types, got %+v", legacy)
	}
	if legacy[0].ID != "wt_legacy_task" || !legacy[0].SubCompatible {
		t.Fatalf("expected canonical 任务 first on legacy payload, got %+v", legacy[0])
	}
}

func TestWave46FetchSplitContextSubCompatibleAndCredScopedCacheKey(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess_w46_ctx")
		if method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"protocolVersion": "2025-03-26"},
			})
			return
		}
		params, _ := rpc["params"].(map[string]any)
		toolName := strings.TrimPrefix(strAny(params["name"]), "yunxiao__")
		args, _ := params["arguments"].(map[string]any)

		var text string
		switch toolName {
		case "get_current_user":
			text = `{"id":"uid_1","name":"测试用户"}`
		case "search_projects":
			text = `{"projects":[{"id":"proj_1","name":"WTFP"}]}`
		case "get_work_item":
			text = `{"id":"wi_parent_1794","workitemType":{"id":"ba102e46bc6a8483d9b7f25c","name":"任务"},"sprint":{"id":"sp_1"}}`
		case "list_work_item_relation_work_item_types":
			text = `[{"relationType":"SUB","workitemTypeList":[{"id":"wt_tech_opt","name":"技术优化","categoryId":"Task","systemDefault":false},{"id":"ba102e46bc6a8483d9b7f25c","name":"任务","categoryId":"Task","systemDefault":true}]}]`
		case "list_work_item_types":
			switch strAny(args["category"]) {
			case "Task":
				text = `[{"id":"wt_tech_opt","name":"技术优化","categoryId":"Task","systemDefault":false},{"id":"ba102e46bc6a8483d9b7f25c","name":"任务","categoryId":"Task","systemDefault":true}]`
			case "Req":
				text = `[{"id":"wt_req_custom","name":"架构需求","categoryId":"Req","systemDefault":false},{"id":"wt_req_default","name":"产品类需求","categoryId":"Req","systemDefault":true}]`
			case "Bug":
				text = `[{"id":"wt_bug_default","name":"缺陷","categoryId":"Bug","systemDefault":true}]`
			}
		case "list_sprints":
			text = `[{"id":"sp_1","name":"1.5.0","status":"DOING"}]`
		case "list_versions":
			text = `[]`
		case "search_workitems":
			text = `[]`
		default:
			text = `{}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      rpc["id"],
			"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": text}}},
		})
	}))
	defer srv.Close()

	y := &YunxiaoAdapter{}
	cfg := domain.DefaultSettings()
	cfg.YunxiaoEndpoint = srv.URL
	cfg.YunxiaoToken = "tok_w46"
	cfg.YunxiaoOrgID = "org_w46"

	// Parent has empty SourceWorkItemTypeID so discoveredWtID path is exercised.
	parent := domain.Task{
		Source:          domain.SourceYunxiao,
		ExternalID:      "wi_parent_1794",
		SourceOrgID:     "org_w46",
		SourceProjectID: "proj_1",
		SourceProject:   "WTFP",
	}

	sc := y.FetchSplitContext(ctx, cfg, parent)
	if sc.DefaultTaskTypeID != "ba102e46bc6a8483d9b7f25c" {
		t.Fatalf("expected DefaultTaskTypeID=ba102e46bc6a8483d9b7f25c (任务), got %q", sc.DefaultTaskTypeID)
	}
	if sc.DefaultReqTypeID != "wt_req_default" {
		t.Fatalf("expected DefaultReqTypeID=wt_req_default (产品类需求), got %q", sc.DefaultReqTypeID)
	}

	subCompatByID := map[string]bool{}
	for _, wt := range sc.WorkitemTypes {
		subCompatByID[wt.ID] = wt.SubCompatible
	}
	if !subCompatByID["ba102e46bc6a8483d9b7f25c"] || !subCompatByID["wt_tech_opt"] {
		t.Fatalf("expected Task SUB types to have SubCompatible=true, got %+v", sc.WorkitemTypes)
	}
	if subCompatByID["wt_req_default"] || subCompatByID["wt_req_custom"] || subCompatByID["wt_bug_default"] {
		t.Fatalf("expected Req/Bug types to have SubCompatible=false under Task parent, got %+v", sc.WorkitemTypes)
	}

	// Verify discoveredWtID typeCacheKey retains credScope prefix (never stores bare org:space:wtID).
	bareKey := "org_w46:proj_1:ba102e46bc6a8483d9b7f25c"
	scopedKey := yunxiaoCredScope(cfg) + "\x00" + bareKey
	y.memberMu.Lock()
	_, hasBare := y.splitTypeCache[bareKey]
	_, hasScoped := y.splitTypeCache[scopedKey]
	subCacheCount := len(y.splitSubTypeCache)
	y.memberMu.Unlock()
	if hasBare {
		t.Fatalf("splitTypeCache must NOT store unscoped key %q after discoveredWtID", bareKey)
	}
	if !hasScoped {
		t.Fatalf("splitTypeCache missing credential-scoped key %q", scopedKey)
	}
	if subCacheCount == 0 {
		t.Fatalf("expected splitSubTypeCache populated")
	}

	y.InvalidateCache()
	y.memberMu.Lock()
	subAfterInv := len(y.splitSubTypeCache)
	y.memberMu.Unlock()
	if subAfterInv != 0 {
		t.Fatalf("expected InvalidateCache to clear splitSubTypeCache, got %d entries", subAfterInv)
	}
}

func TestWave46CreateLinkedSubWorkItemParentVerificationAndRepair(t *testing.T) {
	ctx := context.Background()

	type caseSpec struct {
		name              string
		createResp        string
		getChildResp      string
		subRelErr         bool
		reqCategory       string
		reqTypeID         string
		wantRelType       string
		wantWarningSubstr string
		wantGetChildCalls int
		wantRelCalls      []string
		wantCreateWtID    string
	}

	cases := []caseSpec{
		{
			name:              "dropped_parentId_repaired_via_SUB",
			createResp:        `{"id":"wi_child_a","serialNumber":"WTFP-1835","parentId":null}`,
			getChildResp:      `{"id":"wi_child_a","serialNumber":"WTFP-1835","subject":"子单A","parentId":null}`,
			subRelErr:         false,
			reqCategory:       "Task",
			reqTypeID:         "wt_non_sub_task",
			wantRelType:       "PARENT_CHILD",
			wantWarningSubstr: "",
			wantGetChildCalls: 1,
			wantRelCalls:      []string{"SUB"},
			wantCreateWtID:    "ba102e46bc6a8483d9b7f25c",
		},
		{
			name:              "dropped_parentId_SUB_fails_fallback_ASSOCIATED",
			createResp:        `{"id":"wi_child_b","serialNumber":"WTFP-1834","parentId":null}`,
			getChildResp:      `{"id":"wi_child_b","serialNumber":"WTFP-1834","subject":"子单B","parentId":null}`,
			subRelErr:         true,
			reqCategory:       "Req",
			reqTypeID:         "wt_req_default",
			wantRelType:       "ASSOCIATED",
			wantWarningSubstr: "云效父项类型不支持将该子项挂为「子项」，已自动建立「关联项」关系",
			wantGetChildCalls: 1,
			wantRelCalls:      []string{"SUB", "ASSOCIATED"},
			wantCreateWtID:    "wt_req_default",
		},
		{
			name:              "confirmed_parentId_no_extra_verify_or_relation_calls",
			createResp:        `{"id":"wi_child_c","serialNumber":"WTFP-1836","parentId":"wi_parent_1794"}`,
			getChildResp:      `{"id":"wi_child_c","parentId":"wi_parent_1794"}`,
			subRelErr:         false,
			reqCategory:       "",
			reqTypeID:         "",
			wantRelType:       "PARENT_CHILD",
			wantWarningSubstr: "",
			wantGetChildCalls: 0,
			wantRelCalls:      nil,
			wantCreateWtID:    "ba102e46bc6a8483d9b7f25c",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			getChildCalls := 0
			var relCalls []string
			var createdWtID string

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var rpc map[string]any
				_ = json.NewDecoder(r.Body).Decode(&rpc)
				method, _ := rpc["method"].(string)
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Mcp-Session-Id", "sess_w46_create")
				if method == "initialize" {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0",
						"id":      rpc["id"],
						"result":  map[string]any{"protocolVersion": "2025-03-26"},
					})
					return
				}
				params, _ := rpc["params"].(map[string]any)
				toolName := strings.TrimPrefix(strAny(params["name"]), "yunxiao__")
				args, _ := params["arguments"].(map[string]any)

				switch toolName {
				case "get_current_user":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0", "id": rpc["id"],
						"result": map[string]any{"content": []map[string]any{{"type": "text", "text": `{"id":"64f1234567890abcdef12345","name":"测试开发"}`}}},
					})
				case "list_work_item_relation_work_item_types":
					payload := `[{"relationType":"SUB","workitemTypeList":[{"id":"wt_tech_opt","name":"技术优化","categoryId":"Task","systemDefault":false},{"id":"ba102e46bc6a8483d9b7f25c","name":"任务","categoryId":"Task","systemDefault":true}]}]`
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0", "id": rpc["id"],
						"result": map[string]any{"content": []map[string]any{{"type": "text", "text": payload}}},
					})
				case "get_work_item_type_field_config":
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0", "id": rpc["id"],
						"result": map[string]any{"content": []map[string]any{{"type": "text", "text": `[]`}}},
					})
				case "create_work_item":
					mu.Lock()
					createdWtID = strAny(args["workitemTypeId"])
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0", "id": rpc["id"],
						"result": map[string]any{"content": []map[string]any{{"type": "text", "text": tc.createResp}}},
					})
				case "get_work_item":
					mu.Lock()
					if strAny(args["workItemId"]) != "wi_parent_1794" {
						getChildCalls++
					}
					mu.Unlock()
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0", "id": rpc["id"],
						"result": map[string]any{"content": []map[string]any{{"type": "text", "text": tc.getChildResp}}},
					})
				case "create_workitem_relation_record":
					rt := strAny(args["relationType"])
					mu.Lock()
					relCalls = append(relCalls, rt)
					mu.Unlock()
					if rt == "SUB" && tc.subRelErr {
						_ = json.NewEncoder(w).Encode(map[string]any{
							"jsonrpc": "2.0", "id": rpc["id"],
							"result": map[string]any{
								"isError": true,
								"content": []map[string]any{{"type": "text", "text": "Yunxiao API error (400): 不支持该工作项类型作为子工作项"}},
							},
						})
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0", "id": rpc["id"],
						"result": map[string]any{"content": []map[string]any{{"type": "text", "text": fmt.Sprintf(`{"relationType":%q}`, rt)}}},
					})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0", "id": rpc["id"],
						"result": map[string]any{"content": []map[string]any{{"type": "text", "text": `{}`}}},
					})
				}
			}))
			defer srv.Close()

			y := &YunxiaoAdapter{}
			cfg := domain.DefaultSettings()
			cfg.YunxiaoEndpoint = srv.URL
			cfg.YunxiaoToken = "tok_w46_create"
			cfg.YunxiaoOrgID = "org_w46"

			parent := domain.Task{
				Source:               domain.SourceYunxiao,
				ExternalID:           "wi_parent_1794",
				SourceOrgID:          "org_w46",
				SourceProjectID:      "proj_1",
				SourceProject:        "WTFP",
				SourceWorkItemTypeID: "ba102e46bc6a8483d9b7f25c",
			}

			res, err := y.CreateLinkedSubWorkItem(ctx, cfg, parent, CreateLinkedWorkItemRequest{
				ProjectID:        "proj_1",
				Title:            "测试子任务",
				AssigneeID:       "64f1234567890abcdef12345",
				WorkitemCategory: tc.reqCategory,
				WorkitemTypeID:   tc.reqTypeID,
			})
			if err != nil {
				t.Fatalf("CreateLinkedSubWorkItem failed: %v", err)
			}
			if res.RelationType != tc.wantRelType {
				t.Fatalf("RelationType = %q, want %q (warning=%q)", res.RelationType, tc.wantRelType, res.RelationWarning)
			}
			if tc.wantWarningSubstr == "" && res.RelationWarning != "" {
				t.Fatalf("expected empty RelationWarning, got %q", res.RelationWarning)
			}
			if tc.wantWarningSubstr != "" && !strings.Contains(res.RelationWarning, tc.wantWarningSubstr) {
				t.Fatalf("RelationWarning = %q, want substring %q", res.RelationWarning, tc.wantWarningSubstr)
			}
			if createdWtID != tc.wantCreateWtID {
				t.Fatalf("create_work_item workitemTypeId = %q, want %q", createdWtID, tc.wantCreateWtID)
			}
			if getChildCalls != tc.wantGetChildCalls {
				t.Fatalf("get_work_item(child) calls = %d, want %d", getChildCalls, tc.wantGetChildCalls)
			}
			if strings.Join(relCalls, ",") != strings.Join(tc.wantRelCalls, ",") {
				t.Fatalf("relation calls = %v, want %v", relCalls, tc.wantRelCalls)
			}
		})
	}
}

func TestFetchExistingSubWorkItemsAutoAndExplicit(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	createCalls := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess_w46_sync")
		if method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc["id"],
				"result": map[string]any{"protocolVersion": "2025-03-26"},
			})
			return
		}
		params, _ := rpc["params"].(map[string]any)
		toolName := strings.TrimPrefix(strAny(params["name"]), "yunxiao__")
		args, _ := params["arguments"].(map[string]any)

		send := func(text string) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc["id"],
				"result": map[string]any{"content": []map[string]any{{"type": "text", "text": text}}},
			})
		}

		switch toolName {
		case "create_work_item":
			mu.Lock()
			createCalls++
			mu.Unlock()
			send(`{}`)
		case "get_current_user":
			send(`{"id":"uid_me","name":"冯彰显"}`)
		case "list_workitem_relation_records":
			wiID := strAny(args["workItemId"])
			rel := strAny(args["relationType"])
			if wiID == "wi_2148" && rel == "SUB" {
				// Yunxiao returns relation record id != resourceId!
				send(`[
					{"id":"rel_3","relationType":"SUB","resourceId":"wi_2155","resourceType":"Task"},
					{"id":"rel_2","relationType":"SUB","resourceId":"wi_2154","resourceType":"Task"},
					{"id":"rel_1","relationType":"SUB","resourceId":"wi_2153","resourceType":"Task"}
				]`)
				return
			}
			if wiID == "wi_2155" && rel == "DEPEND_ON" {
				send(`[{"id":"dep_1","relationType":"DEPEND_ON","resourceId":"wi_2154","resourceType":"Task"}]`)
				return
			}
			send(`[]`)
		case "get_work_item":
			switch strAny(args["workItemId"]) {
			case "wi_2153", "WTFP-2153":
				send(`{"id":"wi_2153","serialNumber":"WTFP-2153","subject":"【App】曝光点击上报","status":{"name":"已完成"},"categoryId":"Task","workitemType":{"id":"wt_t","name":"任务"},"parentId":"wi_2148","assignedTo":{"id":"uid_app","name":"陈念鹏"},"space":{"id":"proj_1","name":"APP & Darwin"},"sprint":{"id":"sp_140","name":"OONA-1.4.0"},"gmtCreate":1798117447000}`)
			case "wi_2154", "WTFP-2154":
				send(`{"id":"wi_2154","serialNumber":"WTFP-2154","subject":"【算法】分来源事件归因","status":{"name":"处理中"},"categoryId":"Task","workitemType":{"id":"wt_t","name":"任务"},"parentId":"wi_2148","assignedTo":{"id":"uid_algo","name":"张新锋"},"space":{"id":"proj_1","name":"APP & Darwin"},"sprint":{"id":"sp_150","name":"OONA-1.5.0"},"gmtCreate":1798117448000}`)
			case "wi_2155", "WTFP-2155":
				send(`{"id":"wi_2155","serialNumber":"WTFP-2155","subject":"【服务端/后台】推荐池监控扩展","status":{"name":"已完成"},"categoryId":"Task","workitemType":{"id":"wt_t","name":"任务"},"parentId":"wi_2148","assignedTo":{"id":"uid_be","name":"曹胜东"},"space":{"id":"proj_1","name":"APP & Darwin"},"sprint":{"id":"sp_140","name":"OONA-1.4.0"},"gmtCreate":1798117449000}`)
			default:
				send(`{}`)
			}
		default:
			send(`{}`)
		}
	}))
	defer srv.Close()

	y := &YunxiaoAdapter{}
	cfg := domain.DefaultSettings()
	cfg.YunxiaoEndpoint = srv.URL
	cfg.YunxiaoToken = "tok_w46_sync"
	cfg.YunxiaoOrgID = "org_w46"
	parent := domain.Task{
		ID:              "tsk_2148",
		Source:          domain.SourceYunxiao,
		ExternalID:      "wi_2148",
		SourceOrgID:     "org_w46",
		SourceProjectID: "proj_1",
	}

	// 1. Auto SUB discovery
	got, err := y.FetchExistingSubWorkItems(ctx, cfg, parent, nil)
	if err != nil {
		t.Fatalf("FetchExistingSubWorkItems auto: %v", err)
	}
	if createCalls != 0 {
		t.Fatalf("must NEVER call create_work_item, got %d", createCalls)
	}
	if len(got.Items) != 3 {
		t.Fatalf("expected 3 SUB items, got %d: %+v", len(got.Items), got.Items)
	}
	if got.Items[0].SerialNumber != "WTFP-2153" || got.Items[1].SerialNumber != "WTFP-2154" || got.Items[2].SerialNumber != "WTFP-2155" {
		t.Fatalf("expected chronological order 2153,2154,2155, got %s,%s,%s", got.Items[0].SerialNumber, got.Items[1].SerialNumber, got.Items[2].SerialNumber)
	}
	if len(got.Items[2].DependsOnYXIDs) != 1 || got.Items[2].DependsOnYXIDs[0] != "wi_2154" {
		t.Fatalf("expected WTFP-2155 DEPEND_ON wi_2154, got %+v", got.Items[2].DependsOnYXIDs)
	}

	// 2. Explicit binding by serial numbers
	exp, err := y.FetchExistingSubWorkItems(ctx, cfg, parent, []string{"WTFP-2154", "WTFP-2155"})
	if err != nil {
		t.Fatalf("FetchExistingSubWorkItems explicit: %v", err)
	}
	if len(exp.Items) != 2 || exp.Items[0].ID != "wi_2154" || exp.Items[1].ID != "wi_2155" {
		t.Fatalf("explicit binding mismatch: %+v", exp.Items)
	}
}
