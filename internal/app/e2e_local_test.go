package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type e2eHandle struct {
	sid     string
	aborted atomic.Bool
}

func (h *e2eHandle) SendInput(context.Context, string) error { return nil }
func (h *e2eHandle) Abort() error                            { h.aborted.Store(true); return nil }
func (h *e2eHandle) Detach() error                           { return nil }
func (h *e2eHandle) Detachable() bool                        { return false }
func (h *e2eHandle) SessionID() string                       { return h.sid }

type e2eControllableRunner struct {
	mu       sync.Mutex
	emits    map[string]func(agents.AgentEvent)
	sessions map[string]*e2eHandle
}

func (r *e2eControllableRunner) StationID() domain.StationID { return domain.StationClaude }
func (r *e2eControllableRunner) Start(_ context.Context, spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.emits == nil {
		r.emits = map[string]func(agents.AgentEvent){}
		r.sessions = map[string]*e2eHandle{}
	}
	h := &e2eHandle{sid: "e2e-sess-" + spec.TaskID}
	r.emits[spec.TaskID] = emit
	r.sessions[spec.TaskID] = h
	emit(agents.AgentEvent{Kind: agents.EventSessionID, SessionID: h.sid})
	emit(agents.AgentEvent{Kind: agents.EventStep, Step: &domain.StepEvent{
		TaskID: spec.TaskID, RunID: spec.RunID, Timestamp: time.Now().Local().Format("15:04:05"),
		Kind: "THINK", Title: "E2E 启动分析任务上下文",
	}})
	return h, nil
}

// TestLocalEndToEndRealBrowser boots a real isolated SQLite + Scheduler + app.Service HTTP/SSE server
// serving the real ui/ assets and drives it end-to-end with real Edge Headless CDP.
func TestLocalEndToEndRealBrowser(t *testing.T) {
	driverPath := strings.TrimSpace(os.Getenv("STARHELM_E2E_DRIVER"))
	if driverPath == "" {
		t.Skip("STARHELM_E2E_DRIVER not set")
	}
	if _, err := os.Stat(driverPath); err != nil {
		t.Skipf("E2E driver script not present at %s", driverPath)
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not on PATH")
	}

	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// Seed a realistic Yunxiao task with SourceAssigneeID and out-of-order comments, PLUS a legacy Dida "undone" task
	if err := st.SaveTask(ctx, domain.Task{
		ID:               "yx_seed_1",
		Source:           domain.SourceYunxiao,
		ExternalID:       "wi-e2e-1",
		SourceOrgID:      "org-e2e",
		SourceLabel:      "云效 · WTFP-E2E",
		SourceProject:    "APP & Darwin",
		SourceChannel:    "APP & Darwin",
		SourceRequester:  "李婷婷",
		SourceAssignee:   "张工",
		SourceAssigneeID: "uid-yx-999",
		SourceStatus:     "待处理",
		SourceStatusID:   "100005",
		Title:            "云效种子任务",
		Description:      "初始云效描述",
		Status:           domain.StatusInbox,
		Comments: []domain.TaskComment{
			{ID: "c1", Author: "张工", IsMine: true, CreatedAt: "11-28 17:20", Content: "最早评论"},
			{ID: "c2", Author: "张工", IsMine: true, CreatedAt: "11-28 20:57", Content: "最新评论"},
			{ID: "c3", Author: "李婷婷", IsMine: false, CreatedAt: "11-28 19:36", Content: "中间评论"},
		},
	}); err != nil {
		t.Fatalf("SaveTask yx_seed_1: %v", err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID:           "dida_legacy_1",
		Source:       domain.SourceDida,
		ExternalID:   "dida-ext-1",
		SourceLabel:  "滴答 · 收集箱",
		SourceStatus: "undone",
		Title:        "滴答旧英文状态兼容验证",
		Status:       domain.StatusInbox,
	}); err != nil {
		t.Fatalf("SaveTask dida_legacy_1: %v", err)
	}

	var sseMu sync.Mutex
	sseClients := map[chan string]struct{}{}
	broadcast := func(ev string, payload any) {
		b, _ := json.Marshal(map[string]any{"event": ev, "payload": payload})
		msg := "data: " + string(b) + "\n\n"
		sseMu.Lock()
		for ch := range sseClients {
			select {
			case ch <- msg:
			default:
			}
		}
		sseMu.Unlock()
	}

	runner := &e2eControllableRunner{}
	reg := agents.NewRegistry()
	reg.Register(runner)
	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), reg, nil, broadcast)
	sched.RefreshProbes(ctx)
	svc := NewService(st, sched, nil, nil, true)

	uiDir, err := filepath.Abs(filepath.Join("..", "..", "ui"))
	if err != nil {
		t.Fatalf("resolve uiDir: %v", err)
	}
	rawIndex, err := os.ReadFile(filepath.Join(uiDir, "index.html"))
	if err != nil {
		t.Fatalf("read ui/index.html: %v", err)
	}
	bridgeScript := `<script>
window.starhelmCall = async (action, payload) => {
  const resp = await fetch('/rpc', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ action, payload: payload === undefined ? null : payload })
  });
  const data = await resp.json();
  if (!resp.ok || data.error) throw new Error(data.error || ('HTTP ' + resp.status));
  return data.result;
};
const __es = new EventSource('/events');
__es.onmessage = (e) => {
  try {
    const m = JSON.parse(e.data);
    if (window.__starhelmEvent) window.__starhelmEvent(m.event, m.payload);
  } catch {}
};
</script>`
	patchedIndex := strings.Replace(string(rawIndex), `<script src="app.js"></script>`, bridgeScript+`<script src="/app.js"></script>`, 1)

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(patchedIndex))
			return
		}
		http.FileServer(http.Dir(uiDir)).ServeHTTP(w, r)
	})
	mux.HandleFunc("/rpc", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Action  string          `json:"action"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error()})
			return
		}
		res, err := svc.Call(r.Context(), req.Action, req.Payload)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": res})
	})
	mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", 500)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		ch := make(chan string, 512)
		sseMu.Lock()
		sseClients[ch] = struct{}{}
		sseMu.Unlock()
		defer func() {
			sseMu.Lock()
			delete(sseClients, ch)
			sseMu.Unlock()
		}()
		for {
			select {
			case <-r.Context().Done():
				return
			case msg := <-ch:
				_, _ = fmt.Fprint(w, msg)
				flusher.Flush()
			}
		}
	})
	mux.HandleFunc("/e2e/emit-step", func(w http.ResponseWriter, r *http.Request) {
		tid := r.URL.Query().Get("taskId")
		runner.mu.Lock()
		emitFn := runner.emits[tid]
		runner.mu.Unlock()
		if emitFn != nil {
			emitFn(agents.AgentEvent{Kind: agents.EventStep, Step: &domain.StepEvent{
				TaskID: tid, Timestamp: time.Now().Local().Format("15:04:05"),
				Kind: "OUT", Title: "E2E实时增量步骤验证通过",
			}})
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/e2e/emit-checkpoint", func(w http.ResponseWriter, r *http.Request) {
		tid := r.URL.Query().Get("taskId")
		cpID := r.URL.Query().Get("cpId")
		if cpID == "" {
			cpID = "cp_e2e_1"
		}
		runner.mu.Lock()
		emitFn := runner.emits[tid]
		runner.mu.Unlock()
		if emitFn != nil {
			emitFn(agents.AgentEvent{Kind: agents.EventCheckpoint, Checkpoint: &domain.Checkpoint{
				ID: cpID, TaskID: tid, Kind: "high_risk", Title: "高危操作审批",
				Prompt:   "检测到高危命令，请确认是否放行",
				Command:  "git push --force origin main",
				Options:  []string{"放行该动作", "拒绝并继续本地修改"},
				HighRisk: true,
			}})
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/e2e/emit-complete", func(w http.ResponseWriter, r *http.Request) {
		tid := r.URL.Query().Get("taskId")
		runner.mu.Lock()
		emitFn := runner.emits[tid]
		runner.mu.Unlock()
		if emitFn != nil {
			emitFn(agents.AgentEvent{Kind: agents.EventCompleted, Summary: "E2E智能体已完成代码修改与单测验证"})
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/e2e/flood-steps", func(w http.ResponseWriter, r *http.Request) {
		tid := r.URL.Query().Get("taskId")
		runner.mu.Lock()
		emitFn := runner.emits[tid]
		runner.mu.Unlock()
		if emitFn != nil {
			for i := 1; i <= 185; i++ {
				emitFn(agents.AgentEvent{Kind: agents.EventStep, Step: &domain.StepEvent{
					TaskID: tid, Timestamp: time.Now().Local().Format("15:04:05"),
					Kind: "OUT", Title: fmt.Sprintf("压力洪峰步骤 #%d", i),
				}})
			}
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/e2e/push-state", func(w http.ResponseWriter, r *http.Request) {
		broadcast("state:changed", nil)
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/e2e/seed-term-task", func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			ID     string `json:"id"`
			Screen string `json:"screen"`
		}
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if p.ID == "" {
			p.ID = "orca_term_render_e2e"
		}
		_ = st.SaveTask(ctx, domain.Task{
			ID:          p.ID,
			Source:      domain.SourceLocal,
			ExternalID:  p.ID,
			Title:       "实时终端渲染综合验收",
			Status:      domain.StatusReview,
			StationID:   domain.StationOrca,
			StationName: "Orca",
			SessionID:   "orca_pty:term-e2e-1",
			Phase:       "待验收",
			Detachable:  true,
		})
		_ = st.SaveTaskScreen(ctx, p.ID, p.Screen)
		broadcast("state:changed", nil)
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/e2e/session-aborted", func(w http.ResponseWriter, r *http.Request) {
		tid := r.URL.Query().Get("taskId")
		runner.mu.Lock()
		h := runner.sessions[tid]
		runner.mu.Unlock()
		if h != nil && h.aborted.Load() {
			_, _ = w.Write([]byte("1"))
		} else {
			_, _ = w.Write([]byte("0"))
		}
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	runCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "node", driverPath)
	cmd.Env = append(os.Environ(),
		"STARHELM_E2E_URL="+srv.URL,
		"STARHELM_E2E_DIR="+t.TempDir(),
	)
	out, err := cmd.CombinedOutput()
	t.Logf("E2E output:\n%s", string(out))
	if err != nil {
		t.Fatalf("Real Local E2E failed: %v", err)
	}
}
