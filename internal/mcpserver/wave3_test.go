package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestCallRunningGUICachesWakeCredsAndRecoversOn401(t *testing.T) {
	dataRoot := t.TempDir()
	var token atomic.Value
	token.Store("tok-v1")

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		want := "Bearer " + token.Load().(string)
		if r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"pong": true}})
	}))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "http://")
	_ = os.WriteFile(filepath.Join(dataRoot, "wake.addr"), []byte(addr), 0o600)
	_ = os.WriteFile(filepath.Join(dataRoot, "wake.token"), []byte("tok-v1"), 0o600)

	s := NewServer(dataRoot, nil, nil)
	ctx := context.Background()

	// 1. First call loads and caches wake.addr + wake.token.
	res, ok, err := s.callRunningGUI(ctx, "ping", json.RawMessage(`{}`))
	if err != nil || !ok || res == nil {
		t.Fatalf("first callRunningGUI failed: ok=%v err=%v res=%v", ok, err, res)
	}

	// 2. Rotate token on GUI server + update wake.token on disk -> cached client hits 401, invalidates, reloads, and succeeds seamlessly!
	token.Store("tok-v2")
	_ = os.WriteFile(filepath.Join(dataRoot, "wake.token"), []byte("tok-v2"), 0o600)

	res2, ok2, err2 := s.callRunningGUI(ctx, "ping", json.RawMessage(`{}`))
	if err2 != nil || !ok2 || res2 == nil {
		t.Fatalf("expected transparent 401 recovery after wake.token rotation, got ok=%v err=%v res=%v", ok2, err2, res2)
	}
	if hits.Load() != 3 {
		t.Fatalf("expected 3 HTTP calls (1 ok + 1 401 + 1 retry ok), got %d", hits.Load())
	}
}

func TestMCPServerListTasksAndSummaryLightFallback(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	ctx := context.Background()
	now := time.Now().UTC()
	_ = st.SaveTask(ctx, domain.Task{ID: "t_inbox", Title: "Inbox Task", Status: domain.StatusInbox, Source: domain.SourceLocal, CreatedAt: now, UpdatedAt: now})
	_ = st.SaveTask(ctx, domain.Task{ID: "t_done", Title: "Done Task", Status: domain.StatusDone, Source: domain.SourceLocal, CreatedAt: now, UpdatedAt: now})
	_ = st.SaveTask(ctx, domain.Task{ID: "t_arch", Title: "Archived Task", Status: domain.StatusArchived, Source: domain.SourceLocal, CreatedAt: now, UpdatedAt: now})

	s := NewServer("", st, nil)
	tasks, err := s.listTasksFallback(ctx, "done", "", "", 10)
	if err != nil || len(tasks) != 1 || tasks[0].ID != "t_done" {
		t.Fatalf("expected 1 done task via ListTasksByStatuses, got len=%d err=%v", len(tasks), err)
	}
	active, err := s.listTasksFallback(ctx, "", "", "", 10)
	if err != nil || len(active) != 2 {
		t.Fatalf("expected 2 non-archived tasks via ListTasksLight, got len=%d err=%v", len(active), err)
	}
}
