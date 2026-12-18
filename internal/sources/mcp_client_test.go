package sources

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestMCPClientStatelessSessionCachesInitialize(t *testing.T) {
	var initCalls atomic.Int32
	var toolCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		// Intentionally omit Mcp-Session-Id to mirror Alibaba Cloud Yunxiao stateless MCP gateway.
		if method == "initialize" {
			initCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"protocolVersion": "2025-03-26"},
			})
			return
		}
		if method == "tools/call" {
			toolCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": `{"ok":true}`}},
				},
			})
			return
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	c1 := NewMCPClient(srv.URL, "tok_stateless_1", 5*time.Second)
	for i := 0; i < 3; i++ {
		out, err := c1.CallTool(context.Background(), "search_projects", map[string]any{})
		if err != nil {
			t.Fatalf("c1 call %d failed: %v", i, err)
		}
		if out != `{"ok":true}` {
			t.Fatalf("unexpected output: %q", out)
		}
	}

	// Brand-new MCPClient instance targeting the same endpoint + token should reuse the cached stateless state.
	c2 := NewMCPClient(srv.URL, "tok_stateless_1", 5*time.Second)
	if _, err := c2.CallTool(context.Background(), "search_workitems", map[string]any{}); err != nil {
		t.Fatalf("c2 call failed: %v", err)
	}

	if got := initCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 initialize call for stateless server, got %d", got)
	}
	if got := toolCalls.Load(); got != 4 {
		t.Fatalf("expected 4 tools/call RPCs, got %d", got)
	}
}

func TestMCPClientReadOnlyRetryAndMutatingNoRetry(t *testing.T) {
	var readAttempts atomic.Int32
	var writeAttempts atomic.Int32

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
			if name == "yunxiao__search_workitems" {
				if readAttempts.Add(1) == 1 {
					w.WriteHeader(http.StatusServiceUnavailable)
					_, _ = w.Write([]byte("upstream temporarily unavailable"))
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0",
					"id":      rpc["id"],
					"result": map[string]any{
						"content": []map[string]any{{"type": "text", "text": `[]`}},
					},
				})
				return
			}
			if name == "yunxiao__create_work_item" {
				writeAttempts.Add(1)
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte("upstream temporarily unavailable"))
				return
			}
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	c := NewMCPClient(srv.URL, "tok_retry_test", 5*time.Second)

	// Read-only tool must retry transient 503 and succeed.
	out, err := c.CallTool(context.Background(), "yunxiao__search_workitems", map[string]any{})
	if err != nil {
		t.Fatalf("expected read-only tool to recover after transient 503, got: %v", err)
	}
	if out != `[]` || readAttempts.Load() != 2 {
		t.Fatalf("expected out=[] with 2 attempts, got out=%q attempts=%d", out, readAttempts.Load())
	}

	// Mutating tool must NOT retry on transient transport/5xx error.
	_, err = c.CallTool(context.Background(), "yunxiao__create_work_item", map[string]any{"subject": "test"})
	if err == nil {
		t.Fatalf("expected mutating tool to fail on 503")
	}
	if got := writeAttempts.Load(); got != 1 {
		t.Fatalf("mutating tool MUST NOT be retried on transient error, got %d attempts", got)
	}
}

func TestYunxiaoAdapterCachesOrgAndProjects(t *testing.T) {
	var (
		mu         sync.Mutex
		initCount  int
		toolCounts = map[string]int{}
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		// Stateless server (no Mcp-Session-Id)
		if method == "initialize" {
			mu.Lock()
			initCount++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"protocolVersion": "2025-03-26"},
			})
			return
		}
		if method == "tools/call" {
			params, _ := rpc["params"].(map[string]any)
			toolName, _ := params["name"].(string)
			mu.Lock()
			toolCounts[toolName]++
			mu.Unlock()
			var text string
			switch toolName {
			case "get_current_organization_info", "yunxiao__get_current_organization_info":
				text = `{"lastOrganization":"org_123"}`
			case "search_projects", "yunxiao__search_projects":
				text = `[{"id":"proj_1","name":"OONA"}]`
			case "search_workitems", "yunxiao__search_workitems":
				text = `[{"id":"wi_1","subject":"测试任务","status":{"name":"待处理"},"categoryId":"Task"}]`
			default:
				text = `{}`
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

	adapter := &YunxiaoAdapter{}
	cfg := domain.DefaultSettings()
	cfg.YunxiaoEndpoint = srv.URL
	cfg.YunxiaoToken = "tok_yx_cache"
	cfg.YunxiaoOrgID = ""

	res1, err := adapter.FetchOpen(context.Background(), cfg)
	if err != nil {
		t.Fatalf("FetchOpen 1 failed: %v", err)
	}
	if len(res1.Tasks) != 1 {
		t.Fatalf("expected 1 task on poll 1, got %d", len(res1.Tasks))
	}

	res2, err := adapter.FetchOpen(context.Background(), cfg)
	if err != nil {
		t.Fatalf("FetchOpen 2 failed: %v", err)
	}
	if len(res2.Tasks) != 1 {
		t.Fatalf("expected 1 task on poll 2, got %d", len(res2.Tasks))
	}

	mu.Lock()
	defer mu.Unlock()
	if initCount != 1 {
		t.Fatalf("expected 1 initialize across 2 polls, got %d", initCount)
	}
	if toolCounts["get_current_organization_info"] != 1 {
		t.Fatalf("expected org info cached (1 call), got %+v", toolCounts)
	}
	if toolCounts["search_projects"] != 1 {
		t.Fatalf("expected projects cached (1 call), got %+v", toolCounts)
	}
	if toolCounts["search_workitems"] != 2 {
		t.Fatalf("expected 2 search_workitems calls, got %+v", toolCounts)
	}
}

type flakyAdapter struct {
	id    string
	name  string
	mu    sync.Mutex
	err   error
	items []domain.Task
}

func (f *flakyAdapter) ID() string   { return f.id }
func (f *flakyAdapter) Name() string { return f.name }
func (f *flakyAdapter) FetchOpen(ctx context.Context, cfg domain.AppSettings) (FetchResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return FetchResult{}, f.err
	}
	return FetchResult{Tasks: f.items, Complete: true}, nil
}
func (f *flakyAdapter) Writeback(ctx context.Context, cfg domain.AppSettings, task domain.Task, note string) (string, error) {
	return "", nil
}
func (f *flakyAdapter) CreateRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) (domain.Task, error) {
	return task, nil
}
func (f *flakyAdapter) UpdateRemoteTask(ctx context.Context, cfg domain.AppSettings, task domain.Task) error {
	return nil
}

func TestSyncerTransientBlipGraceAndAuthImmediateFailure(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	ad := &flakyAdapter{
		id:   "yunxiao",
		name: "云效工作项",
		items: []domain.Task{
			{ExternalID: "wi_1", Source: domain.SourceYunxiao, Title: "正常任务", Status: domain.StatusInbox},
		},
	}
	syncer := NewSyncer(st, ad)
	cfg := domain.DefaultSettings()

	// 1. Initial healthy sync
	s1, ok := syncer.SyncByID(context.Background(), cfg, "yunxiao")
	if !ok || !s1.Ready || s1.ItemCount != 1 {
		t.Fatalf("expected initial sync healthy, got %+v", s1)
	}

	// 2. Single transient blip -> stays Ready=true with LastSuccessAt & ItemCount preserved
	ad.mu.Lock()
	ad.err = errors.New("获取云效项目列表失败: Post https://openapi-rdc.aliyuncs.com/ai/mcp: EOF")
	ad.mu.Unlock()
	s2, _ := syncer.SyncByID(context.Background(), cfg, "yunxiao")
	if !s2.Ready || s2.ItemCount != 1 || s2.LastSuccessAt == nil || s2.LastError == "" {
		t.Fatalf("expected single transient blip to stay Ready=true, got %+v", s2)
	}

	// 3. Second consecutive transient error -> flips Ready=false
	s3, _ := syncer.SyncByID(context.Background(), cfg, "yunxiao")
	if s3.Ready || s3.Reason == "" {
		t.Fatalf("expected 2nd consecutive transient error to flip Ready=false, got %+v", s3)
	}

	// 4. Recovery resets error streak
	ad.mu.Lock()
	ad.err = nil
	ad.mu.Unlock()
	s4, _ := syncer.SyncByID(context.Background(), cfg, "yunxiao")
	if !s4.Ready || s4.LastError != "" {
		t.Fatalf("expected recovery sync to be Ready=true with empty LastError, got %+v", s4)
	}

	// 5. Auth error (401) must flip Ready=false immediately on the 1st failure (no grace window)
	ad.mu.Lock()
	ad.err = errors.New("云效组织识别失败: MCP HTTP 401: invalid token")
	ad.mu.Unlock()
	s5, _ := syncer.SyncByID(context.Background(), cfg, "yunxiao")
	if s5.Ready || s5.Reason == "" {
		t.Fatalf("expected 401 auth error to immediately flip Ready=false, got %+v", s5)
	}
}
