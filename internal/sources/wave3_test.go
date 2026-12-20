package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func newMockYunxiaoMCPServer(t *testing.T, handler func(toolName string, args map[string]any) any) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			JSONRPC string `json:"jsonrpc"`
			ID      any    `json:"id"`
			Method  string `json:"method"`
			Params  struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if req.Method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"serverInfo":      map[string]any{"name": "mock-yunxiao", "version": "1.0"},
				},
			})
			return
		}
		if req.Method == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		resObj := handler(req.Params.Name, req.Params.Arguments)
		rawBytes, _ := json.Marshal(resObj)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result": map[string]any{
				"content": []map[string]any{{"type": "text", "text": string(rawBytes)}},
			},
		})
	}))
}

func argInt(args map[string]any, key string, def int) int {
	if v, ok := args[key].(float64); ok && int(v) > 0 {
		return int(v)
	}
	return def
}

func TestYunxiaoPaginationProjectsWorkitemsAndComments(t *testing.T) {
	var projPages, wiPages, cmtPages atomic.Int32
	srv := newMockYunxiaoMCPServer(t, func(tool string, args map[string]any) any {
		page := argInt(args, "page", 1)
		switch {
		case strings.HasSuffix(tool, "search_projects"):
			projPages.Add(1)
			if page == 1 {
				out := make([]map[string]any, 30)
				for i := 0; i < 30; i++ {
					out[i] = map[string]any{"id": fmt.Sprintf("p%d", i+1), "name": fmt.Sprintf("Proj%d", i+1)}
				}
				return out
			}
			return []map[string]any{{"id": "p31", "name": "Proj31"}}

		case strings.HasSuffix(tool, "search_workitems"):
			wiPages.Add(1)
			if fmt.Sprint(args["spaceId"]) != "p31" {
				return []map[string]any{}
			}
			if page == 1 {
				return []map[string]any{
					{"id": "wi1", "subject": "Item 1", "status": map[string]any{"name": "开发中", "id": "s1"}},
					{"id": "wi2", "subject": "Item 2", "status": map[string]any{"name": "开发中", "id": "s1"}},
				}
			}
			return []map[string]any{
				{"id": "wi3", "subject": "Item 3", "status": map[string]any{"name": "开发中", "id": "s1"}},
			}

		case strings.HasSuffix(tool, "list_work_item_comments"):
			cmtPages.Add(1)
			if page == 1 {
				out := make([]map[string]any, 50)
				for i := 0; i < 50; i++ {
					out[i] = map[string]any{"id": fmt.Sprintf("c%d", i+1), "content": fmt.Sprintf("Comment %d", i+1), "user": map[string]any{"name": "Alice"}}
				}
				return out
			}
			return []map[string]any{
				{"id": "c51", "content": "Comment 51", "user": map[string]any{"name": "Bob"}},
				{"id": "c52", "content": "Comment 52", "user": map[string]any{"name": "Bob"}},
			}
		default:
			return map[string]any{"id": "u1", "name": "Me", "organizationId": "org1"}
		}
	})
	defer srv.Close()

	adapter := &YunxiaoAdapter{}
	cfg := domain.AppSettings{
		YunxiaoEndpoint: srv.URL,
		YunxiaoToken:    "tok",
		YunxiaoOrgID:    "org1",
		YunxiaoPerPage:  2,
		YunxiaoScope:    "assigned_self",
	}
	res, err := adapter.FetchOpen(context.Background(), cfg)
	if err != nil {
		t.Fatalf("FetchOpen error: %v", err)
	}
	if !res.Complete {
		t.Fatalf("expected Complete=true when last page is partial")
	}
	if projPages.Load() != 2 {
		t.Fatalf("expected 2 project pages fetched, got %d", projPages.Load())
	}
	if len(res.Tasks) != 3 {
		t.Fatalf("expected 3 workitems across 2 pages from p31, got %d", len(res.Tasks))
	}

	cmts, err := adapter.FetchComments(context.Background(), cfg, domain.Task{
		SourceOrgID: "org1",
		ExternalID:  "wi1",
	})
	if err != nil {
		t.Fatalf("FetchComments error: %v", err)
	}
	if cmtPages.Load() != 2 || len(cmts) != 52 {
		t.Fatalf("expected 52 comments across 2 pages, got pages=%d count=%d", cmtPages.Load(), len(cmts))
	}
}

func TestYunxiaoPaginationSafetyCapMarksIncomplete(t *testing.T) {
	srv := newMockYunxiaoMCPServer(t, func(tool string, args map[string]any) any {
		page := argInt(args, "page", 1)
		switch {
		case strings.HasSuffix(tool, "search_projects"):
			return []map[string]any{{"id": "p1", "name": "Proj1"}}
		case strings.HasSuffix(tool, "search_workitems"):
			// Always return a full page of 2 distinct items -> hits 20-page safety cap!
			return []map[string]any{
				{"id": fmt.Sprintf("wi_%d_a", page), "subject": "A", "status": map[string]any{"name": "开发中"}},
				{"id": fmt.Sprintf("wi_%d_b", page), "subject": "B", "status": map[string]any{"name": "开发中"}},
			}
		default:
			return map[string]any{"id": "u1", "name": "Me", "organizationId": "org1"}
		}
	})
	defer srv.Close()

	adapter := &YunxiaoAdapter{}
	cfg := domain.AppSettings{
		YunxiaoEndpoint: srv.URL,
		YunxiaoToken:    "tok",
		YunxiaoOrgID:    "org1",
		YunxiaoPerPage:  2,
		YunxiaoScope:    "assigned_self",
	}
	res, err := adapter.FetchOpen(context.Background(), cfg)
	if err != nil {
		t.Fatalf("FetchOpen error: %v", err)
	}
	if res.Complete {
		t.Fatalf("expected Complete=false when hitting 20-page safety cap so syncer never falsely auto-archives tasks")
	}
	if len(res.Tasks) != 40 {
		t.Fatalf("expected 40 workitems across 20 pages, got %d", len(res.Tasks))
	}
}

func TestPruneMediaDirEvictsOldAndOverBudget(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	oldFile := filepath.Join(dir, "old.png")
	midFile := filepath.Join(dir, "mid.png")
	freshFile := filepath.Join(dir, "fresh.png")
	_ = os.WriteFile(oldFile, make([]byte, 100), 0o644)
	_ = os.WriteFile(midFile, make([]byte, 300), 0o644)
	_ = os.WriteFile(freshFile, make([]byte, 300), 0o644)
	_ = os.Chtimes(oldFile, now.Add(-40*24*time.Hour), now.Add(-40*24*time.Hour))
	_ = os.Chtimes(midFile, now.Add(-2*time.Hour), now.Add(-2*time.Hour))
	_ = os.Chtimes(freshFile, now, now)

	removed := pruneMediaDir(dir, 400, 30*24*time.Hour, now)
	if removed != 2 {
		t.Fatalf("expected 2 files removed (old + mid over 400B budget), got %d", removed)
	}
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("expected old file evicted")
	}
	if _, err := os.Stat(midFile); !os.IsNotExist(err) {
		t.Fatalf("expected mid file evicted to stay within maxBytes")
	}
	if _, err := os.Stat(freshFile); err != nil {
		t.Fatalf("expected fresh (<1m) file preserved: %v", err)
	}
}
