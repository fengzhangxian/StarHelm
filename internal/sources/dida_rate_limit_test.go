package sources

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestDidaProjectCacheAutoRefreshAndCommentThrottling(t *testing.T) {
	var (
		mu             sync.Mutex
		toolCounts     = map[string]int{}
		commentByTask  = map[string]string{}
		tasksPayload   []map[string]any
		projectsList   = []map[string]any{{"id": "proj_1", "name": "问题排查"}}
	)
	for i := 1; i <= 6; i++ {
		tid := "dt_task_" + string(rune('0'+i))
		tasksPayload = append(tasksPayload, map[string]any{
			"id":           tid,
			"projectId":    "proj_1",
			"title":        "钉钉待办 " + tid,
			"content":      "来源：钉钉\ndingtalk:cid:msg" + string(rune('0'+i)),
			"status":       0,
			"tags":         []string{"钉钉待办"},
			"modifiedTime": "2026-12-10T10:00:00.000+0800",
		})
		commentByTask[tid] = `[{"id":"c1","title":"【进展】初始进展 ` + tid + `","createdTime":"2026-12-10T10:00:00+0800"}]`
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess_dida_cache_test")
		if method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{"protocolVersion": "2025-03-26"}})
			return
		}
		if method == "tools/call" {
			params, _ := rpc["params"].(map[string]any)
			toolName, _ := params["name"].(string)
			args, _ := params["arguments"].(map[string]any)
			mu.Lock()
			toolCounts[toolName]++
			var text string
			switch toolName {
			case "list_projects":
				b, _ := json.Marshal(projectsList)
				text = string(b)
			case "filter_tasks":
				b, _ := json.Marshal(tasksPayload)
				text = string(b)
			case "get_comment":
				tid, _ := args["task_id"].(string)
				text = commentByTask[tid]
			default:
				text = "{}"
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": text}}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{}})
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)
	adapter := &DidaAdapter{nowFn: func() time.Time { return now }}
	cfg := domain.DefaultSettings()
	cfg.DidaEndpoint = srv.URL
	cfg.DidaTimeRange = "all"

	// Task 6 is already done locally; tasks 1..5 are active.
	hints := DidaSyncHints{
		HasLocalSnapshot: true,
		KnownExternalIDs: map[string]bool{
			"dt_task_1": true, "dt_task_2": true, "dt_task_3": true,
			"dt_task_4": true, "dt_task_5": true, "dt_task_6": true,
		},
		ActiveExternalIDs: map[string]bool{
			"dt_task_1": true, "dt_task_2": true, "dt_task_3": true,
			"dt_task_4": true, "dt_task_5": true,
		},
	}
	ctx := WithDidaSyncHints(context.Background(), hints)

	// Poll 1: fetches list_projects (1), filter_tasks (1), and capped get_comment (4 of 5 active; skips done task 6).
	res1, err := adapter.FetchOpen(ctx, cfg)
	if err != nil {
		t.Fatalf("poll 1 failed: %v", err)
	}
	if len(res1.Tasks) != 6 {
		t.Fatalf("expected 6 tasks, got %d", len(res1.Tasks))
	}
	mu.Lock()
	if toolCounts["list_projects"] != 1 || toolCounts["filter_tasks"] != 1 || toolCounts["get_comment"] != 4 {
		t.Fatalf("poll 1 unexpected tool counts: %+v", toolCounts)
	}
	mu.Unlock()

	// Poll 2 (+15s): list_projects served from cache (0), filter_tasks (1), get_comment fetches ONLY the 5th active task (1)!
	now = now.Add(15 * time.Second)
	res2, err := adapter.FetchOpen(ctx, cfg)
	if err != nil {
		t.Fatalf("poll 2 failed: %v", err)
	}
	mu.Lock()
	if toolCounts["list_projects"] != 1 || toolCounts["filter_tasks"] != 2 || toolCounts["get_comment"] != 5 {
		t.Fatalf("poll 2 unexpected tool counts (expected list_projects=1, filter_tasks=2, get_comment=5): %+v", toolCounts)
	}
	mu.Unlock()
	// Verify cached LatestProgress is still populated on all 5 active tasks!
	progressCount := 0
	for _, tk := range res2.Tasks {
		if strings.HasPrefix(tk.LatestProgress, "【进展】初始进展 ") {
			progressCount++
		}
	}
	if progressCount != 5 {
		t.Fatalf("expected cached LatestProgress on all 5 active tasks, got %d", progressCount)
	}

	// Poll 3 (+15s): steady-state 15s tick -> 0 list_projects, 0 get_comment, ONLY 1 filter_tasks!
	now = now.Add(15 * time.Second)
	if _, err := adapter.FetchOpen(ctx, cfg); err != nil {
		t.Fatalf("poll 3 failed: %v", err)
	}
	mu.Lock()
	if toolCounts["list_projects"] != 1 || toolCounts["filter_tasks"] != 3 || toolCounts["get_comment"] != 5 {
		t.Fatalf("poll 3 steady state must only call filter_tasks, got: %+v", toolCounts)
	}
	mu.Unlock()

	// Poll 4 (+15s): task 1 modifiedTime bumps + a brand-new list proj_new appears ->
	// auto-refreshes list_projects once for proj_new AND fetches get_comment for modified task 1 immediately!
	now = now.Add(15 * time.Second)
	mu.Lock()
	projectsList = append(projectsList, map[string]any{"id": "proj_new", "name": "新建清单"})
	tasksPayload[0]["modifiedTime"] = "2026-12-10T10:05:00.000+0800"
	commentByTask["dt_task_1"] = `[{"id":"c2","title":"【进展】刚更新的新进展","createdTime":"2026-12-10T10:05:00+0800"}]`
	tasksPayload = append(tasksPayload, map[string]any{
		"id":        "plain_new_list_task",
		"projectId": "proj_new",
		"title":     "新清单里的普通任务",
		"status":    0,
	})
	mu.Unlock()

	res4, err := adapter.FetchOpen(ctx, cfg)
	if err != nil {
		t.Fatalf("poll 4 failed: %v", err)
	}
	mu.Lock()
	if toolCounts["list_projects"] != 2 || toolCounts["get_comment"] != 6 {
		t.Fatalf("poll 4 expected list_projects=2 (auto-refresh) and get_comment=6 (modifiedTime change), got: %+v", toolCounts)
	}
	mu.Unlock()
	foundNewProjName := false
	foundUpdatedProg := false
	for _, tk := range res4.Tasks {
		if tk.ExternalID == "plain_new_list_task" && tk.SourceProject == "新建清单" {
			foundNewProjName = true
		}
		if tk.ExternalID == "dt_task_1" && tk.LatestProgress == "【进展】刚更新的新进展" {
			foundUpdatedProg = true
		}
	}
	if !foundNewProjName {
		t.Fatalf("expected unknown projectId to auto-refresh and resolve name '新建清单'")
	}
	if !foundUpdatedProg {
		t.Fatalf("expected modified task to immediately refresh LatestProgress")
	}

	// Poll 5 (+160s > 150s TTL): comment cache expires, active tasks refresh (capped at 4).
	now = now.Add(160 * time.Second)
	if _, err := adapter.FetchOpen(ctx, cfg); err != nil {
		t.Fatalf("poll 5 failed: %v", err)
	}
	mu.Lock()
	if toolCounts["get_comment"] != 10 {
		t.Fatalf("poll 5 expected 4 refreshed comments (total 10), got: %+v", toolCounts)
	}
	mu.Unlock()
}

func TestDidaRateLimitCooldownNoFallbackStormAndSyncerStatus(t *testing.T) {
	var (
		rateLimitOn atomic.Bool
		httpCalls   atomic.Int32
		fallbackCnt atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess_dida_rl_test")
		if method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{"protocolVersion": "2025-03-26"}})
			return
		}
		if method == "tools/call" {
			httpCalls.Add(1)
			params, _ := rpc["params"].(map[string]any)
			toolName, _ := params["name"].(string)
			if toolName == "get_project_with_undone_tasks" {
				fallbackCnt.Add(1)
			}
			if rateLimitOn.Load() && (toolName == "filter_tasks" || toolName == "list_projects") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc["id"],
					"result": map[string]any{
						"isError": true,
						"content": []map[string]any{{
							"type": "text",
							"text": "Error executing tool " + toolName + ": TickTick API error [rate_limit_exceeded]: Query rate limit exceeded. Maximum 300 requests per 5 minutes. Please retry later. (Retry-After: 300)",
						}},
					},
				})
				return
			}
			var text string
			switch toolName {
			case "list_projects":
				text = `[{"id":"p1","name":"任务"},{"id":"p2","name":"后续跟踪"}]`
			case "filter_tasks":
				text = `[{"id":"t1","projectId":"p1","title":"正常任务","status":0}]`
			default:
				text = `{}`
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": text}}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{}})
	}))
	defer srv.Close()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	now := time.Date(2026, 12, 11, 2, 10, 0, 0, time.UTC)
	adapter := &DidaAdapter{nowFn: func() time.Time { return now }}
	syncer := NewSyncer(st, adapter)
	cfg := domain.DefaultSettings()
	cfg.DidaEndpoint = srv.URL
	cfg.DidaTimeRange = "all"

	// 1. Initial healthy sync succeeds -> populates LastSuccessAt and ItemCount=1.
	s1, ok := syncer.SyncByID(context.Background(), cfg, "dida365")
	if !ok || !s1.Ready || s1.ItemCount != 1 || s1.RateLimited {
		t.Fatalf("expected healthy initial sync, got %+v", s1)
	}

	// 2. Upstream starts returning rate_limit_exceeded on filter_tasks (Retry-After: 300).
	rateLimitOn.Store(true)
	now = now.Add(15 * time.Second)
	s2, _ := syncer.SyncByID(context.Background(), cfg, "dida365")
	if s2.Ready || !s2.RateLimited || s2.RetryAfterAt == nil {
		t.Fatalf("expected RateLimited status with RetryAfterAt, got %+v", s2)
	}
	if s2.LastSuccessAt == nil || s2.ItemCount != 1 {
		t.Fatalf("expected previous LastSuccessAt & ItemCount=1 to be preserved during cooldown, got %+v", s2)
	}
	if fallbackCnt.Load() != 0 {
		t.Fatalf("filter_tasks rate-limit MUST NOT trigger get_project_with_undone_tasks fallback storm, got %d", fallbackCnt.Load())
	}

	// 3. Subsequent 15s ticks during 300s cooldown must make ZERO HTTP calls!
	callsAfterRL := httpCalls.Load()
	for i := 0; i < 5; i++ {
		now = now.Add(15 * time.Second)
		sc, _ := syncer.SyncByID(context.Background(), cfg, "dida365")
		if sc.Ready || !sc.RateLimited {
			t.Fatalf("expected cooldown to remain active on tick %d, got %+v", i, sc)
		}
	}
	if httpCalls.Load() != callsAfterRL {
		t.Fatalf("expected ZERO HTTP calls during cooldown, got %d extra calls", httpCalls.Load()-callsAfterRL)
	}

	// 4. Manual force refresh bypasses cooldown and recovers immediately once upstream unblocks!
	rateLimitOn.Store(false)
	sManual, _ := syncer.SyncByID(WithForceDidaRefresh(context.Background()), cfg, "dida365")
	if !sManual.Ready || sManual.RateLimited || sManual.ItemCount != 1 {
		t.Fatalf("expected manual force refresh to recover cleanly, got %+v", sManual)
	}
}

func TestDidaInspectMissingTaskCachesFilteredAndRespectsCooldown(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess_dida_insp_test")
		if method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{"protocolVersion": "2025-03-26"}})
			return
		}
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      rpc["id"],
			"result": map[string]any{"content": []map[string]any{{
				"type": "text",
				"text": `{"id":"ext_old","projectId":"p1","status":0,"dueDate":"2020-01-01T10:00:00+0800"}`,
			}}},
		})
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 11, 2, 20, 0, 0, time.UTC)
	adapter := &DidaAdapter{nowFn: func() time.Time { return now }}
	cfg := domain.DefaultSettings()
	cfg.DidaEndpoint = srv.URL
	cfg.DidaTimeRange = "7d"
	task := domain.Task{ExternalID: "ext_old", SourceProjectID: "p1"}

	info1 := adapter.InspectMissingTask(context.Background(), cfg, task)
	if info1.Kind != RemoteStateFiltered {
		t.Fatalf("expected RemoteStateFiltered, got %+v", info1)
	}
	now = now.Add(15 * time.Second)
	info2 := adapter.InspectMissingTask(context.Background(), cfg, task)
	if info2.Kind != RemoteStateFiltered || calls.Load() != 1 {
		t.Fatalf("expected 2nd inspect within 2m to hit cache (calls=1), got info=%+v calls=%d", info2, calls.Load())
	}
	now = now.Add(3 * time.Minute)
	_ = adapter.InspectMissingTask(context.Background(), cfg, task)
	if calls.Load() != 2 {
		t.Fatalf("expected inspect after 2m TTL to re-query (calls=2), got %d", calls.Load())
	}
}

func TestDidaInspectMissingDingTalkTaskClosesCompletedAndKeepsOpenFiltered(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess_dida_dt_insp_test")
		if method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{"protocolVersion": "2025-03-26"}})
			return
		}
		params, _ := rpc["params"].(map[string]any)
		args, _ := params["arguments"].(map[string]any)
		tid, _ := args["task_id"].(string)
		payload := `{"id":"ext_dt_open_old","projectId":"p1","status":0,"dueDate":"2020-01-01T10:00:00+0800"}`
		if tid == "ext_dt_done" {
			payload = `{"id":"ext_dt_done","projectId":"p1","status":2,"completedTime":"2026-12-14T17:17:46+0800"}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      rpc["id"],
			"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": payload}}},
		})
	}))
	defer srv.Close()

	adapter := &DidaAdapter{}
	cfg := domain.DefaultSettings()
	cfg.DidaEndpoint = srv.URL
	cfg.DidaTimeRange = "7d"

	// 1. Completed on Dida365 / another device -> MUST return RemoteStateCompleted even with DidaTimeRange="7d"
	doneTask := domain.Task{
		ID:              "tsk_dt_done",
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "ext_dt_done",
		SourceProjectID: "p1",
		DingTalkAnchor:  "dingtalk:cid123:msg1",
		Status:          domain.StatusInbox,
	}
	infoDone := adapter.InspectMissingTask(context.Background(), cfg, doneTask)
	if infoDone.Kind != RemoteStateCompleted {
		t.Fatalf("expected RemoteStateCompleted for completed dingtalk_dida task, got %+v", infoDone)
	}

	// 2. Still open (status=0) but outside 7d filter -> MUST return RemoteStateOpen (not falsely archived)
	openOldTask := domain.Task{
		ID:              "tsk_dt_open_old",
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "ext_dt_open_old",
		SourceProjectID: "p1",
		DingTalkAnchor:  "dingtalk:cid123:msg2",
		Status:          domain.StatusInbox,
	}
	infoOpen := adapter.InspectMissingTask(context.Background(), cfg, openOldTask)
	if infoOpen.Kind != RemoteStateOpen {
		t.Fatalf("expected RemoteStateOpen for still-open filtered dingtalk_dida task, got %+v", infoOpen)
	}

	// 3. Full Syncer cycle with DidaTimeRange="7d": completed dingtalk_dida MUST be inspected and archived,
	//    while still-open dingtalk_dida stays in StatusInbox; InspectSingleTask MUST also match SourceDingTalkDida.
	st, err := store.Open(filepath.Join(t.TempDir(), "test.sqlite"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	now := time.Now().UTC().Add(-10 * time.Minute)
	doneTask.CreatedAt = now
	doneTask.UpdatedAt = now
	doneTask.LastSyncedAt = &now
	openOldTask.CreatedAt = now
	openOldTask.UpdatedAt = now
	openOldTask.LastSyncedAt = &now
	if err := st.SaveTask(context.Background(), doneTask); err != nil {
		t.Fatalf("SaveTask doneTask: %v", err)
	}
	if err := st.SaveTask(context.Background(), openOldTask); err != nil {
		t.Fatalf("SaveTask openOldTask: %v", err)
	}

	ad := &inspectingFakeAdapter{
		fakeAdapter: fakeAdapter{id: "dida365", name: "滴答清单", items: nil},
		inspections: map[string]RemoteTaskInspection{
			"ext_dt_done":     {Kind: RemoteStateCompleted, StatusID: "completed", StatusName: "已完成"},
			"ext_dt_open_old": {Kind: RemoteStateOpen, StatusID: "undone", StatusName: "未完成"},
		},
	}
	syncer := NewSyncer(st, ad)
	syncer.SyncAll(context.Background(), cfg)

	gotDone, _ := st.GetTask(context.Background(), "tsk_dt_done")
	if gotDone.Status != domain.StatusArchived || gotDone.SourceStatus != "已完成" {
		t.Fatalf("expected completed dingtalk_dida task to be auto-archived even when DidaTimeRange=7d, got status=%s sourceStatus=%q", gotDone.Status, gotDone.SourceStatus)
	}
	gotOpen, _ := st.GetTask(context.Background(), "tsk_dt_open_old")
	if gotOpen.Status != domain.StatusInbox {
		t.Fatalf("expected still-open dingtalk_dida task to remain in inbox, got status=%s", gotOpen.Status)
	}

	// Verify InspectSingleTask matches SourceDingTalkDida against dida365 adapter
	ad.inspections["ext_dt_open_old"] = RemoteTaskInspection{Kind: RemoteStateCompleted, StatusID: "completed", StatusName: "已完成"}
	changed, singleInfo := syncer.InspectSingleTask(context.Background(), cfg, "tsk_dt_open_old")
	if !changed || singleInfo.Kind != RemoteStateCompleted {
		t.Fatalf("expected InspectSingleTask to match SourceDingTalkDida and close it, got changed=%v info=%+v", changed, singleInfo)
	}
	gotOpenAfter, _ := st.GetTask(context.Background(), "tsk_dt_open_old")
	if gotOpenAfter.Status != domain.StatusArchived {
		t.Fatalf("expected InspectSingleTask to archive tsk_dt_open_old, got status=%s", gotOpenAfter.Status)
	}
}
