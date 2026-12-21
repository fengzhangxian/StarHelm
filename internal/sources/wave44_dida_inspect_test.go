package sources

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func newWave44MockDidaInspectServer(t *testing.T, tasksByID map[string]map[string]any) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var getTaskCalls atomic.Int32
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
			var text string
			if name == "get_task_by_id" {
				getTaskCalls.Add(1)
				tid, _ := args["task_id"].(string)
				if payload, ok := tasksByID[tid]; ok {
					b, _ := json.Marshal(payload)
					text = string(b)
				} else {
					text = "{}"
				}
			} else {
				text = "{}"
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
	t.Cleanup(srv.Close)
	return srv, &getTaskCalls
}

func TestWave44DidaInspectCacheKeyIncludesInboxFilter(t *testing.T) {
	srv, calls := newWave44MockDidaInspectServer(t, map[string]map[string]any{
		"dida-inbox-1": {
			"id":          "dida-inbox-1",
			"projectId":   "inbox12345",
			"projectName": "收集箱",
			"title":       "Inbox task",
			"status":      0,
		},
	})

	fixedNow := time.Date(2026, 12, 21, 2, 0, 0, 0, time.UTC)
	adapter := &DidaAdapter{nowFn: func() time.Time { return fixedNow }}

	cfg := domain.DefaultSettings()
	cfg.DidaEndpoint = srv.URL
	cfg.DidaToken = "same-token"
	cfg.DidaTimeRange = "all"
	cfg.DidaIncludeInbox = true

	task := domain.Task{
		Source:          domain.SourceDida,
		ExternalID:      "dida-inbox-1",
		SourceProjectID: "inbox12345",
		SourceProject:   "收集箱",
	}

	got1 := adapter.InspectMissingTask(context.Background(), cfg, task)
	if got1.Kind != RemoteStateOpen {
		t.Fatalf("expected RemoteStateOpen with DidaIncludeInbox=true, got %+v", got1)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 RPC call on cold lookup, got %d", calls.Load())
	}

	// Identical filter settings within TTL must still hit cache.
	gotHit := adapter.InspectMissingTask(context.Background(), cfg, task)
	if gotHit.Kind != RemoteStateOpen || calls.Load() != 1 {
		t.Fatalf("expected cache hit with identical config, got %+v calls=%d", gotHit, calls.Load())
	}

	// Flipping ONLY DidaIncludeInbox to false under identical credentials within TTL must miss cache and return RemoteStateFiltered.
	cfg.DidaIncludeInbox = false
	got2 := adapter.InspectMissingTask(context.Background(), cfg, task)
	if got2.Kind != RemoteStateFiltered {
		t.Fatalf("expected RemoteStateFiltered with DidaIncludeInbox=false, got %+v", got2)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected cache miss (2 RPC calls) after DidaIncludeInbox changed, got %d", calls.Load())
	}
}

func TestWave44DidaInspectCacheKeyIncludesListAndTimeRangeFilters(t *testing.T) {
	srv, calls := newWave44MockDidaInspectServer(t, map[string]map[string]any{
		"dida-proj-1": {
			"id":          "dida-proj-1",
			"projectId":   "proj-work",
			"projectName": "工作",
			"title":       "Work task",
			"status":      0,
			"dueDate":     "2025-01-15T10:00:00.000+0000",
		},
	})

	fixedNow := time.Date(2026, 12, 21, 2, 0, 0, 0, time.UTC)
	adapter := &DidaAdapter{nowFn: func() time.Time { return fixedNow }}

	cfg := domain.DefaultSettings()
	cfg.DidaEndpoint = srv.URL
	cfg.DidaToken = "same-token"
	cfg.DidaIncludeInbox = true
	cfg.DidaTimeRange = "all"

	task := domain.Task{
		Source:          domain.SourceDida,
		ExternalID:      "dida-proj-1",
		SourceProjectID: "proj-work",
		SourceProject:   "工作",
	}

	// 1. Open under all-time + no list exclusions.
	if got := adapter.InspectMissingTask(context.Background(), cfg, task); got.Kind != RemoteStateOpen {
		t.Fatalf("expected RemoteStateOpen initially, got %+v", got)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 RPC call, got %d", calls.Load())
	}

	// 2. Adding ExcludedDidaLists within TTL must bypass cache and return RemoteStateFiltered.
	cfgExcl := cfg
	cfgExcl.ExcludedDidaLists = []string{" proj-other ", "proj-work", "proj-other"}
	if got := adapter.InspectMissingTask(context.Background(), cfgExcl, task); got.Kind != RemoteStateFiltered {
		t.Fatalf("expected RemoteStateFiltered with ExcludedDidaLists, got %+v", got)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 RPC calls after ExcludedDidaLists change, got %d", calls.Load())
	}

	// 2b. Reordered / deduplicated equivalent ExcludedDidaLists should hit the normalized cache entry.
	cfgExclReordered := cfg
	cfgExclReordered.ExcludedDidaLists = []string{"proj-work", "proj-other"}
	if got := adapter.InspectMissingTask(context.Background(), cfgExclReordered, task); got.Kind != RemoteStateFiltered {
		t.Fatalf("expected RemoteStateFiltered on normalized equivalent ExcludedDidaLists, got %+v", got)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected cache hit (2 RPC calls) for equivalent normalized ExcludedDidaLists, got %d", calls.Load())
	}

	// 3. Switching to DidaIncludeLists excluding proj-work must miss cache and return RemoteStateFiltered.
	cfgInc := cfg
	cfgInc.DidaIncludeLists = []string{"proj-personal"}
	if got := adapter.InspectMissingTask(context.Background(), cfgInc, task); got.Kind != RemoteStateFiltered {
		t.Fatalf("expected RemoteStateFiltered with DidaIncludeLists mismatch, got %+v", got)
	}
	if calls.Load() != 3 {
		t.Fatalf("expected 3 RPC calls after DidaIncludeLists change, got %d", calls.Load())
	}

	// 4. Switching DidaTimeRange from "all" to "today" within TTL must miss cache and return RemoteStateFiltered.
	cfgToday := cfg
	cfgToday.DidaTimeRange = "today"
	if got := adapter.InspectMissingTask(context.Background(), cfgToday, task); got.Kind != RemoteStateFiltered {
		t.Fatalf("expected RemoteStateFiltered with DidaTimeRange=today, got %+v", got)
	}
	if calls.Load() != 4 {
		t.Fatalf("expected 4 RPC calls after DidaTimeRange change, got %d", calls.Load())
	}

	// 5. Switching custom date window from matching -> non-matching within TTL must not serve stale Open.
	cfgCustomMatch := cfg
	cfgCustomMatch.DidaTimeRange = "custom"
	cfgCustomMatch.DidaStartDate = "2025-01-01"
	cfgCustomMatch.DidaEndDate = "2025-01-31"
	if got := adapter.InspectMissingTask(context.Background(), cfgCustomMatch, task); got.Kind != RemoteStateOpen {
		t.Fatalf("expected RemoteStateOpen for matching custom window, got %+v", got)
	}
	if calls.Load() != 5 {
		t.Fatalf("expected 5 RPC calls after custom window match, got %d", calls.Load())
	}

	cfgCustomMiss := cfgCustomMatch
	cfgCustomMiss.DidaStartDate = "2026-06-01"
	cfgCustomMiss.DidaEndDate = "2026-06-30"
	if got := adapter.InspectMissingTask(context.Background(), cfgCustomMiss, task); got.Kind != RemoteStateFiltered {
		t.Fatalf("expected RemoteStateFiltered for non-matching custom window, got %+v", got)
	}
	if calls.Load() != 6 {
		t.Fatalf("expected 6 RPC calls after custom window change, got %d", calls.Load())
	}
}

func TestWave44DidaInspectCacheKeyIncludesSourceAndDingTalkAnchor(t *testing.T) {
	srv, calls := newWave44MockDidaInspectServer(t, map[string]map[string]any{
		"dida-dt-1": {
			"id":          "dida-dt-1",
			"projectId":   "inbox999",
			"projectName": "收集箱",
			"title":       "DingTalk-originated inbox todo",
			"status":      0,
		},
	})

	fixedNow := time.Date(2026, 12, 21, 2, 0, 0, 0, time.UTC)
	adapter := &DidaAdapter{nowFn: func() time.Time { return fixedNow }}

	cfg := domain.DefaultSettings()
	cfg.DidaEndpoint = srv.URL
	cfg.DidaToken = "same-token"
	cfg.DidaIncludeInbox = false
	cfg.DidaTimeRange = "all"

	dtTask := domain.Task{
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "dida-dt-1",
		SourceProjectID: "inbox999",
		DingTalkAnchor:  "dt-anchor-1",
	}
	if got := adapter.InspectMissingTask(context.Background(), cfg, dtTask); got.Kind != RemoteStateOpen {
		t.Fatalf("expected RemoteStateOpen for DingTalk-anchored task, got %+v", got)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 RPC call, got %d", calls.Load())
	}

	// Clearing DingTalkAnchor under identical credentials within TTL must miss cache and return RemoteStateFiltered.
	noAnchor := dtTask
	noAnchor.DingTalkAnchor = ""
	if got := adapter.InspectMissingTask(context.Background(), cfg, noAnchor); got.Kind != RemoteStateFiltered {
		t.Fatalf("expected RemoteStateFiltered without DingTalkAnchor, got %+v", got)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 RPC calls after DingTalkAnchor cleared, got %d", calls.Load())
	}

	// Changing task.Source to SourceDida with same ExternalID must also miss cache.
	didaTask := dtTask
	didaTask.Source = domain.SourceDida
	if got := adapter.InspectMissingTask(context.Background(), cfg, didaTask); got.Kind != RemoteStateFiltered {
		t.Fatalf("expected RemoteStateFiltered for SourceDida with DidaIncludeInbox=false, got %+v", got)
	}
	if calls.Load() != 3 {
		t.Fatalf("expected 3 RPC calls after task.Source changed, got %d", calls.Load())
	}
}
