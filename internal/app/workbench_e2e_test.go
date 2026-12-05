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

func wbRunGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return string(out)
}

// TestReviewWorkbenchRealBrowser boots a real multi-repo git workspace + SQLite + Scheduler + app.Service
// and drives EVERY Review Workbench feature end-to-end inside a real Chromium/Edge browser via CDP.
func TestReviewWorkbenchRealBrowser(t *testing.T) {
	driverPath := strings.TrimSpace(os.Getenv("STARHELM_WB_E2E_DRIVER"))
	if driverPath == "" {
		t.Skip("STARHELM_WB_E2E_DRIVER not set")
	}
	if _, err := os.Stat(driverPath); err != nil {
		t.Skipf("WB E2E driver script not present at %s", driverPath)
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not on PATH")
	}

	ctx := context.Background()
	parentDir := t.TempDir()
	svcDir := filepath.Join(parentDir, "svc-api")
	webDir := filepath.Join(parentDir, "web-ui")
	for _, d := range []string{svcDir, webDir} {
		if err := os.MkdirAll(filepath.Join(d, "src"), 0o755); err != nil {
			t.Fatal(err)
		}
		wbRunGit(t, d, "init")
		wbRunGit(t, d, "config", "user.email", "test@starhelm.local")
		wbRunGit(t, d, "config", "user.name", "StarHelm Test")
	}
	// Seed initial committed files in svc-api and web-ui
	_ = os.WriteFile(filepath.Join(svcDir, "app.go"), []byte("package main\n\nfunc hello() string {\n\treturn \"old\"\n}\n"), 0o644)
	_ = os.WriteFile(filepath.Join(svcDir, "user_wip.go"), []byte("package main\n// original\n"), 0o644)
	_ = os.WriteFile(filepath.Join(svcDir, "src", "中文 模块.go"), []byte("package src\n\nfunc Name() string { return \"旧名\" }"), 0o644) // intentionally no trailing newline!
	wbRunGit(t, svcDir, "add", ".")
	wbRunGit(t, svcDir, "commit", "-m", "init svc-api")

	_ = os.WriteFile(filepath.Join(webDir, "index.js"), []byte("export const v = 1;\n"), 0o644)
	wbRunGit(t, webDir, "add", ".")
	wbRunGit(t, webDir, "commit", "-m", "init web-ui")

	// User pre-existing dirty edit (MUST be protected during rollback!)
	_ = os.WriteFile(filepath.Join(svcDir, "user_wip.go"), []byte("package main\n// user local wip MUST survive rollback\n"), 0o644)

	// Agent edits:
	// 1. Partial staged + unstaged edit in app.go (same line #4 replaced -> tests del/add line number collision!)
	_ = os.WriteFile(filepath.Join(svcDir, "app.go"), []byte("package main\n\nfunc hello() string {\n\treturn \"staged-v1\"\n}\n"), 0o644)
	wbRunGit(t, svcDir, "add", "app.go")
	_ = os.WriteFile(filepath.Join(svcDir, "app.go"), []byte("package main\n\nfunc hello() string {\n\treturn \"final-v2\"\n}\n// unstaged tail\n"), 0o644)
	// 2. Chinese filename with space & no trailing newline
	_ = os.WriteFile(filepath.Join(svcDir, "src", "中文 模块.go"), []byte("package src\n\nfunc Name() string { return \"新名\" }"), 0o644)
	// 3. Untracked new file containing debug log so static cross-review flags it with svc-api/ prefix!
	_ = os.WriteFile(filepath.Join(svcDir, "new_helper.js"), []byte("export function helper() {\n  console.log('debug leak');\n  // TODO: remove later\n  return 42;\n}\n"), 0o644)
	// 4. Large 280-line untracked file to test large-diff render speed & scroll preservation on comment toggle!
	var bigBuf strings.Builder
	bigBuf.WriteString("package main\n\n")
	for i := 1; i <= 280; i++ {
		fmt.Fprintf(&bigBuf, "func fn%03d() int { return %d }\n", i, i)
	}
	_ = os.WriteFile(filepath.Join(svcDir, "big_module.go"), []byte(bigBuf.String()), 0o644)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// Configure Dev profile with onboarding completed so workbench is enabled and Yunxiao is unconfigured (pure local multi-repo test)
	_, _ = st.UpdateSettings(ctx, func(c *domain.AppSettings) error {
		c.RoleProfile = domain.RoleDev
		f := domain.FeaturesForRole(domain.RoleDev)
		c.Features = &f
		c.OnboardingCompleted = true
		c.YunxiaoEndpoint = ""
		c.YunxiaoToken = ""
		return nil
	})

	runner := &e2eControllableRunner{}
	reg := agents.NewRegistry()
	reg.Register(runner)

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

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), reg, nil, broadcast)
	svc := NewService(st, sched, nil, nil, true)

	// Seed a local review task pointing to the multi-repo parentDir, with isCodeTask=false initially (reproducing the multi-repo disappearance bug!)
	task := domain.Task{
		ID:            "tsk_wb_multirepo",
		Source:        domain.SourceLocal,
		ExternalID:    "wb_1",
		SourceLabel:   "本地任务",
		Title:         "修复 svc-api 问候语并补充中文模块与工具函数",
		Description:   "1. 修改 svc-api/app.go 返回值\n2. 更新 svc-api/src/中文 模块.go\n3. 新增 svc-api/new_helper.js",
		Status:        domain.StatusReview,
		StationID:     domain.StationClaude,
		StationName:   "Claude Code",
		SessionID:     "sess-wb-1",
		Detachable:    true,
		RepoPath:      parentDir,
		WorkspacePath: parentDir,
		IsCodeTask:    false, // intentionally false to test multi-repo visibility fix!
		Summary:       "已完成 svc-api/app.go、svc-api/src/中文 模块.go 和 svc-api/new_helper.js 修改。",
		CreatedAt:     time.Now().UTC(),
		UpdatedAt:     time.Now().UTC(),
		// Pre-dispatch baseline recording user_wip.go so surgical rollback protects it!
		Baseline: &domain.WorkspaceBaseline{
			RepoPath: parentDir,
			Branch:   "master",
			PreExistingDirty: map[string]string{
				"svc-api/user_wip.go": "user-hash",
			},
			CapturedAt: time.Now().UTC(),
		},
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatal(err)
	}

	uiDir, err := filepath.Abs(filepath.Join("..", "..", "ui"))
	if err != nil {
		t.Fatal(err)
	}
	rawIndex, err := os.ReadFile(filepath.Join(uiDir, "index.html"))
	if err != nil {
		t.Fatal(err)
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
	mux.HandleFunc("/e2e/add-late-file", func(w http.ResponseWriter, r *http.Request) {
		_ = os.WriteFile(filepath.Join(svcDir, "late_edit.go"), []byte("package main\nfunc late() {}\n"), 0o644)
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/e2e/check-disk", func(w http.ResponseWriter, r *http.Request) {
		appBytes, _ := os.ReadFile(filepath.Join(svcDir, "app.go"))
		wipBytes, _ := os.ReadFile(filepath.Join(svcDir, "user_wip.go"))
		_, newHelperErr := os.Stat(filepath.Join(svcDir, "new_helper.js"))
		_, lateErr := os.Stat(filepath.Join(svcDir, "late_edit.go"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"appReverted":      strings.Contains(string(appBytes), `"old"`),
			"userWipProtected": strings.Contains(string(wipBytes), "MUST survive rollback"),
			"newHelperDeleted": os.IsNotExist(newHelperErr),
			"lateDeleted":      os.IsNotExist(lateErr),
		})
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
	t.Logf("Review Workbench E2E output:\n%s", string(out))
	if err != nil {
		t.Fatalf("Review Workbench Real Browser E2E failed: %v", err)
	}
}
