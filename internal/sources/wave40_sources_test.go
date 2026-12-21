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
	"time"

	"starhelm/internal/domain"
)

func newWave40MockYunxiaoServer(t *testing.T, serverTag string) (*httptest.Server, func(tool string) int) {
	t.Helper()
	var mu sync.Mutex
	counts := map[string]int{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess_w40_"+serverTag)

		if method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"protocolVersion": "2025-03-26"},
			})
			return
		}
		if method != "tools/call" {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{}})
			return
		}

		params, _ := rpc["params"].(map[string]any)
		toolName, _ := params["name"].(string)
		shortTool := strings.TrimPrefix(toolName, "yunxiao__")
		mu.Lock()
		counts[shortTool]++
		mu.Unlock()

		tok := strings.TrimSpace(r.Header.Get("X-Yunxiao-Token"))
		if tok == "" {
			tok = strings.TrimPrefix(strings.TrimSpace(r.Header.Get("Authorization")), "Bearer ")
		}
		tag := serverTag + "_" + tok

		var text string
		switch shortTool {
		case "get_current_user":
			text = fmt.Sprintf(`{"id":"uid-%s","name":"User-%s"}`, tag, tag)
		case "search_projects":
			text = fmt.Sprintf(`{"projects":[{"id":"proj-same","name":"Proj-%s"}]}`, tag)
		case "list_sprints":
			text = fmt.Sprintf(`{"sprints":[{"id":"sp-%s","name":"Sprint-%s","status":"DOING"}]}`, tag, tag)
		case "list_versions":
			text = fmt.Sprintf(`{"versions":[{"id":"ver-%s","name":"Ver-%s","status":"DOING"}]}`, tag, tag)
		case "list_work_item_relation_work_item_types", "list_work_item_types":
			text = fmt.Sprintf(`{"workitemTypes":[{"id":"wt-%s","name":"Task-%s","categoryId":"Task"}]}`, tag, tag)
		case "search_workitems":
			text = fmt.Sprintf(`{"workitems":[{"id":"wi-%s","assignedTo":{"id":"mem-%s","name":"Member-%s"}}]}`, tag, tag, tag)
		case "get_work_item_type_field_config":
			text = fmt.Sprintf(`{"fields":[{"id":"cf-%s","name":"Field-%s","type":"string","required":true}]}`, tag, tag)
		case "create_work_item":
			text = fmt.Sprintf(`{"workitem":{"id":"child-%s","serialNumber":"SN-%s"}}`, tag, tag)
		default:
			text = "{}"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      rpc["id"],
			"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": text}}},
		})
	}))

	getCount := func(tool string) int {
		mu.Lock()
		defer mu.Unlock()
		return counts[tool]
	}
	return srv, getCount
}

func TestWave40YunxiaoAllFiveCachesScopedByTokenAndEndpoint(t *testing.T) {
	srvA, countA := newWave40MockYunxiaoServer(t, "srvA")
	defer srvA.Close()
	srvB, countB := newWave40MockYunxiaoServer(t, "srvB")
	defer srvB.Close()

	y := &YunxiaoAdapter{}
	ctx := context.Background()

	parent := domain.Task{
		Source:               domain.SourceYunxiao,
		SourceOrgID:          "org-same",
		SourceProjectID:      "proj-same",
		SourceWorkItemTypeID: "wt-parent",
	}

	cfgA1 := domain.DefaultSettings()
	cfgA1.YunxiaoEndpoint = srvA.URL
	cfgA1.YunxiaoToken = "tok1"

	cfgA2 := cfgA1
	cfgA2.YunxiaoToken = "tok2"

	cfgB2 := cfgA2
	cfgB2.YunxiaoEndpoint = srvB.URL

	assertSplitTag := func(t *testing.T, label string, sc YunxiaoSplitContext, wantTag string) {
		t.Helper()
		if len(sc.Projects) != 1 || sc.Projects[0].Name != "Proj-"+wantTag {
			t.Fatalf("%s: projListCache mismatch: got %+v, want Proj-%s", label, sc.Projects, wantTag)
		}
		if len(sc.Sprints) != 1 || sc.Sprints[0].ID != "sp-"+wantTag {
			t.Fatalf("%s: splitMetaCache sprints mismatch: got %+v, want sp-%s", label, sc.Sprints, wantTag)
		}
		if len(sc.Versions) != 1 || sc.Versions[0].ID != "ver-"+wantTag {
			t.Fatalf("%s: splitMetaCache versions mismatch: got %+v, want ver-%s", label, sc.Versions, wantTag)
		}
		if sc.DefaultTaskTypeID != "wt-"+wantTag {
			t.Fatalf("%s: splitTypeCache mismatch: got %q, want wt-%s", label, sc.DefaultTaskTypeID, wantTag)
		}
		foundMember := false
		for _, m := range sc.Members {
			if m.ID == "mem-"+wantTag && m.Name == "Member-"+wantTag {
				foundMember = true
				break
			}
		}
		if !foundMember {
			t.Fatalf("%s: memberCache mismatch: got %+v, want mem-%s", label, sc.Members, wantTag)
		}
	}

	// 1. Initial fetch with cfgA1 populates projListCache, splitMetaCache, splitTypeCache, memberCache.
	sc1 := y.FetchSplitContext(ctx, cfgA1, parent)
	assertSplitTag(t, "cfgA1-cold", sc1, "srvA_tok1")

	projCalls1 := countA("search_projects")
	sprintCalls1 := countA("list_sprints")
	typeCalls1 := countA("list_work_item_types")
	wiCalls1 := countA("search_workitems")

	// 2. Second fetch with identical cfgA1 hits all 4 caches (no extra RPCs).
	sc1Hit := y.FetchSplitContext(ctx, cfgA1, parent)
	assertSplitTag(t, "cfgA1-hit", sc1Hit, "srvA_tok1")
	if countA("search_projects") != projCalls1 || countA("list_sprints") != sprintCalls1 || countA("list_work_item_types") != typeCalls1 || countA("search_workitems") != wiCalls1 {
		t.Fatalf("expected cache hit for identical cfgA1, calls changed: proj=%d->%d sprint=%d->%d type=%d->%d wi=%d->%d",
			projCalls1, countA("search_projects"), sprintCalls1, countA("list_sprints"),
			typeCalls1, countA("list_work_item_types"), wiCalls1, countA("search_workitems"))
	}

	// 3. Changing ONLY YunxiaoToken with identical orgID/projectID MUST miss all 4 caches and fetch srvA_tok2.
	sc2 := y.FetchSplitContext(ctx, cfgA2, parent)
	assertSplitTag(t, "cfgA2-token-change", sc2, "srvA_tok2")
	if countA("search_projects") <= projCalls1 || countA("list_sprints") <= sprintCalls1 || countA("list_work_item_types") <= typeCalls1 || countA("search_workitems") <= wiCalls1 {
		t.Fatalf("expected token change to miss all 4 split caches")
	}

	// 4. Changing YunxiaoEndpoint with identical token/orgID/projectID MUST miss all 4 caches and fetch srvB_tok2.
	sc3 := y.FetchSplitContext(ctx, cfgB2, parent)
	assertSplitTag(t, "cfgB2-endpoint-change", sc3, "srvB_tok2")
	if countB("search_projects") == 0 || countB("list_sprints") == 0 || countB("list_work_item_types") == 0 || countB("search_workitems") == 0 {
		t.Fatalf("expected endpoint change to query srvB for all 4 split caches")
	}

	// 5. Verify fieldConfigCache is scoped by BOTH token and endpoint.
	clientA1 := newYunxiaoMCPClient(srvA.URL, "tok1", 5*time.Second)
	clientA2 := newYunxiaoMCPClient(srvA.URL, "tok2", 5*time.Second)
	clientB2 := newYunxiaoMCPClient(srvB.URL, "tok2", 5*time.Second)

	fcA1 := y.fetchWorkitemTypeFieldConfigs(ctx, clientA1, "org-same", "proj-same", "wt-same")
	if len(fcA1) != 1 || fcA1[0].ID != "cf-srvA_tok1" {
		t.Fatalf("fieldConfigCache cfgA1 mismatch: %+v", fcA1)
	}
	fcCalls1 := countA("get_work_item_type_field_config")
	// Same client hits cache.
	fcA1Hit := y.fetchWorkitemTypeFieldConfigs(ctx, clientA1, "org-same", "proj-same", "wt-same")
	if len(fcA1Hit) != 1 || fcA1Hit[0].ID != "cf-srvA_tok1" || countA("get_work_item_type_field_config") != fcCalls1 {
		t.Fatalf("expected fieldConfigCache hit for clientA1")
	}
	// Token change misses cache.
	fcA2 := y.fetchWorkitemTypeFieldConfigs(ctx, clientA2, "org-same", "proj-same", "wt-same")
	if len(fcA2) != 1 || fcA2[0].ID != "cf-srvA_tok2" || countA("get_work_item_type_field_config") <= fcCalls1 {
		t.Fatalf("expected fieldConfigCache miss on token change, got %+v", fcA2)
	}
	// Endpoint change misses cache.
	fcB2 := y.fetchWorkitemTypeFieldConfigs(ctx, clientB2, "org-same", "proj-same", "wt-same")
	if len(fcB2) != 1 || fcB2[0].ID != "cf-srvB_tok2" || countB("get_work_item_type_field_config") == 0 {
		t.Fatalf("expected fieldConfigCache miss on endpoint change, got %+v", fcB2)
	}

	// 6. Verify CreateLinkedSubWorkItem resolves ProjectName from credential-scoped projListCache (L3253).
	y.memberMu.Lock()
	if _, bareExists := y.projListCache["org-same"]; bareExists {
		y.memberMu.Unlock()
		t.Fatalf("expected projListCache to never store unscoped bare orgID key")
	}
	y.memberMu.Unlock()

	createParent := domain.Task{
		Source:      domain.SourceLocal,
		SourceOrgID: "org-same",
	}
	resA1, err := y.CreateLinkedSubWorkItem(ctx, cfgA1, createParent, CreateLinkedWorkItemRequest{
		Title:          "Subtask A1",
		ProjectID:      "proj-same",
		WorkitemTypeID: "wt-same",
		AssigneeID:     "uid-srvA_tok1",
	})
	if err != nil {
		t.Fatalf("CreateLinkedSubWorkItem cfgA1: %v", err)
	}
	if resA1.ProjectName != "Proj-srvA_tok1" {
		t.Fatalf("expected cfgA1 ProjectName=Proj-srvA_tok1, got %q", resA1.ProjectName)
	}
	resA2, err := y.CreateLinkedSubWorkItem(ctx, cfgA2, createParent, CreateLinkedWorkItemRequest{
		Title:          "Subtask A2",
		ProjectID:      "proj-same",
		WorkitemTypeID: "wt-same",
		AssigneeID:     "uid-srvA_tok2",
	})
	if err != nil {
		t.Fatalf("CreateLinkedSubWorkItem cfgA2: %v", err)
	}
	if resA2.ProjectName != "Proj-srvA_tok2" {
		t.Fatalf("expected cfgA2 ProjectName=Proj-srvA_tok2, got %q", resA2.ProjectName)
	}
}

func TestWave40YunxiaoInvalidateCacheClearsAllState(t *testing.T) {
	// Nil receiver must be safe.
	var nilAdapter *YunxiaoAdapter
	nilAdapter.InvalidateCache()

	srvA, countA := newWave40MockYunxiaoServer(t, "inv")
	defer srvA.Close()

	now := time.Now()
	y := &YunxiaoAdapter{
		memberCache:      map[string]yxMemberCacheEntry{"k": {fetchedAt: now}},
		splitTypeCache:   map[string]yxSplitTypeCacheEntry{"k": {fetchedAt: now}},
		splitMetaCache:   map[string]yxSplitMetaCacheEntry{"k": {fetchedAt: now}},
		projListCache:    map[string]yxProjectListCacheEntry{"k": {fetchedAt: now}},
		fieldConfigCache: map[string]yxFieldConfigCacheEntry{"k": {fetchedAt: now}},
		fetchProjCache:   map[string]yxFetchProjCacheEntry{"k": {fetchedAt: now}},
		orgCacheKey:      "org-key",
		orgIDCache:       "org-1",
		orgIDCacheAt:     now,
		statusCacheKey:   "st-key",
		statusCache:      []domain.TaskStatusOption{{ID: "s1", Name: "Todo"}},
		statusCacheAt:    now,
		curUserKey:       "u-key",
		curUserID:        "u1",
		curUserName:      "Alice",
		curUserAt:        now,
	}

	y.InvalidateCache()

	y.memberMu.Lock()
	if len(y.memberCache) != 0 || len(y.splitTypeCache) != 0 || len(y.splitMetaCache) != 0 ||
		len(y.projListCache) != 0 || len(y.fieldConfigCache) != 0 || len(y.fetchProjCache) != 0 {
		y.memberMu.Unlock()
		t.Fatalf("expected all map caches cleared after InvalidateCache")
	}
	if y.orgCacheKey != "" || y.orgIDCache != "" || !y.orgIDCacheAt.IsZero() ||
		y.statusCacheKey != "" || len(y.statusCache) != 0 || !y.statusCacheAt.IsZero() ||
		y.curUserKey != "" || y.curUserID != "" || y.curUserName != "" || !y.curUserAt.IsZero() {
		y.memberMu.Unlock()
		t.Fatalf("expected all scalar caches cleared after InvalidateCache")
	}
	y.memberMu.Unlock()

	// Populate via live mock calls, invalidate, then verify subsequent calls miss cache and re-fetch.
	ctx := context.Background()
	cfg := domain.DefaultSettings()
	cfg.YunxiaoEndpoint = srvA.URL
	cfg.YunxiaoToken = "tok-live"
	parent := domain.Task{
		Source:               domain.SourceYunxiao,
		SourceOrgID:          "org-live",
		SourceProjectID:      "proj-same",
		SourceWorkItemTypeID: "wt-parent",
	}

	_ = y.FetchSplitContext(ctx, cfg, parent)
	client := newYunxiaoMCPClient(srvA.URL, cfg.YunxiaoToken, 5*time.Second)
	_ = y.fetchWorkitemTypeFieldConfigs(ctx, client, "org-live", "proj-same", "wt-parent")

	projBefore := countA("search_projects")
	sprintBefore := countA("list_sprints")
	typeBefore := countA("list_work_item_types")
	wiBefore := countA("search_workitems")
	fcBefore := countA("get_work_item_type_field_config")

	y.InvalidateCache()

	_ = y.FetchSplitContext(ctx, cfg, parent)
	_ = y.fetchWorkitemTypeFieldConfigs(ctx, client, "org-live", "proj-same", "wt-parent")

	if countA("search_projects") <= projBefore ||
		countA("list_sprints") <= sprintBefore ||
		countA("list_work_item_types") <= typeBefore ||
		countA("search_workitems") <= wiBefore ||
		countA("get_work_item_type_field_config") <= fcBefore {
		t.Fatalf("expected InvalidateCache to force refetch across all 5 caches")
	}
}
