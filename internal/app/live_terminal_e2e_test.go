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
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

// TestLiveTerminalRealBrowser boots a real isolated SQLite + Scheduler + app.Service HTTP/SSE server
// serving the real ui/ assets, intercepts sendTerminalInput to record exact FIFO consecutive sends,
// and verifies consecutive sending, echo stability, error text recovery, IME guard, Markdown/table/fence
// rendering, incremental DOM patching, and scroll-lock protection inside real Chromium/Edge via CDP.
func TestLiveTerminalRealBrowser(t *testing.T) {
	driverPath := strings.TrimSpace(os.Getenv("STARHELM_TERM_E2E_DRIVER"))
	if driverPath == "" {
		t.Skip("STARHELM_TERM_E2E_DRIVER not set")
	}
	if _, err := os.Stat(driverPath); err != nil {
		t.Skipf("Live Terminal E2E driver script not present at %s", driverPath)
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

	// Complete onboarding in Dev profile so Focus terminal renders immediately.
	_, _ = st.UpdateSettings(ctx, func(c *domain.AppSettings) error {
		c.RoleProfile = domain.RoleDev
		f := domain.FeaturesForRole(domain.RoleDev)
		c.Features = &f
		c.OnboardingCompleted = true
		return nil
	})

	initialScreen := strings.Join([]string{
		"> 请帮我检查素材后台全选逻辑并补充说明表格",
		"好的，下面先看一段含分隔线和引用注释的代码示例：",
		"```go",
		"// ──────────────────────────",
		"> 中文注释行不应打断代码块",
		"func selectAllPage(ids []string) int {",
		"    return len(ids)",
		"}",
		"```",
		"代码块之后的正文段落必须保持正常正文样式。",
		"",
		"| 页面名称 | 改动说明 | 状态 |",
		"| --- | --- | --- |",
		"| 素材管理后台 | 新增单页全选与反选 | 已通过 |",
		"| 列表页 |  |  |",
		"",
		"初始输出第 1 行",
		"初始输出第 2 行",
		"初始输出第 3 行",
		"初始输出第 4 行",
		"初始输出第 5 行",
		"初始输出第 6 行",
		"初始输出第 7 行",
		"初始输出第 8 行",
		"初始输出第 9 行",
		"初始输出第 10 行",
		"初始输出第 11 行",
		"初始输出第 12 行",
		"初始输出第 13 行",
		"初始输出第 14 行",
		"初始输出第 15 行",
		"初始输出第 16 行",
		"初始输出第 17 行",
		"初始输出第 18 行",
		"初始输出第 19 行",
		"初始输出第 20 行",
		"初始输出第 21 行",
		"初始输出第 22 行",
		"初始输出第 23 行",
		"初始输出第 24 行",
		"初始输出第 25 行",
		"初始输出第 26 行",
		"初始输出第 27 行",
		"初始输出第 28 行",
		"初始输出第 29 行",
		"初始输出第 30 行",
	}, "\n")

	task := domain.Task{
		ID:          "tsk_term_live",
		Source:      domain.SourceLocal,
		ExternalID:  "term_live_1",
		SourceLabel: "本地任务",
		Title:       "实时终端连续输入与渲染实机验收",
		Status:      domain.StatusRunning,
		StationID:   domain.StationOrca,
		StationName: "Orca",
		SessionID:   "term_e2e_handle_1",
		RepoPath:    "D:\\mywork\\appmng",
		LiveScreen:  initialScreen,
		CreatedAt:   time.Now().UTC(),
		UpdatedAt:   time.Now().UTC(),
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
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

	reg := agents.NewRegistry()
	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), reg, nil, broadcast)
	svc := NewService(st, sched, nil, nil, true)

	var spyMu sync.Mutex
	var receivedInputs []string
	curScreen := initialScreen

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
	injectedIndex := strings.Replace(string(rawIndex), "</head>", bridgeScript+"\n</head>", 1)

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(injectedIndex))
			return
		}
		http.FileServer(http.Dir(uiDir)).ServeHTTP(w, r)
	})
	mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		ch := make(chan string, 64)
		sseMu.Lock()
		sseClients[ch] = struct{}{}
		sseMu.Unlock()
		defer func() {
			sseMu.Lock()
			delete(sseClients, ch)
			sseMu.Unlock()
		}()
		flusher, _ := w.(http.Flusher)
		for {
			select {
			case <-r.Context().Done():
				return
			case msg := <-ch:
				_, _ = fmt.Fprint(w, msg)
				if flusher != nil {
					flusher.Flush()
				}
			}
		}
	})
	mux.HandleFunc("/rpc", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Action  string          `json:"action"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if req.Action == "sendTerminalInput" {
			var p struct {
				TaskID string `json:"taskId"`
				Text   string `json:"text"`
				Enter  bool   `json:"enter"`
			}
			_ = json.Unmarshal(req.Payload, &p)
			if strings.Contains(p.Text, "FAIL_ME") {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": "模拟终端发送超时"})
				return
			}
			// Simulate realistic 80ms CLI send latency while keeping FIFO order!
			time.Sleep(80 * time.Millisecond)
			spyMu.Lock()
			receivedInputs = append(receivedInputs, p.Text)
			spyMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"ok": true}})
			return
		}
		res, err := svc.Call(r.Context(), req.Action, req.Payload)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": res})
	})
	mux.HandleFunc("/e2e/recorded-inputs", func(w http.ResponseWriter, r *http.Request) {
		spyMu.Lock()
		cp := append([]string(nil), receivedInputs...)
		spyMu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"inputs": cp})
	})
	mux.HandleFunc("/e2e/push-screen", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Append string `json:"append"`
			Stale  bool   `json:"stale"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		spyMu.Lock()
		if !body.Stale && body.Append != "" {
			curScreen = curScreen + "\n" + body.Append
		}
		scr := curScreen
		spyMu.Unlock()
		_ = st.SaveTaskScreen(ctx, "tsk_term_live", scr)
		broadcast("task:screen", map[string]any{"taskId": "tsk_term_live", "screen": scr})
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "node", driverPath)
	cmd.Env = append(os.Environ(),
		"STARHELM_E2E_URL="+srv.URL,
		"STARHELM_E2E_DIR="+t.TempDir(),
	)
	out, err := cmd.CombinedOutput()
	t.Logf("Live Terminal E2E output:\n%s", string(out))
	if err != nil {
		t.Fatalf("Live Terminal Real Browser E2E failed: %v", err)
	}
}
