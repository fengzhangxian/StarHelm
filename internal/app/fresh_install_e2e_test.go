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

// TestFreshInstallVirginMachineDefaults verifies backend invariants for a brand-new user on a clean PC
// with zero Dida365, zero DingTalk, zero Yunxiao, zero Magpie, zero CLIs, and zero API keys.
func TestFreshInstallVirginMachineDefaults(t *testing.T) {
	cfg := domain.DefaultSettings()
	if cfg.AutostartEnabled {
		t.Fatal("DefaultSettings().AutostartEnabled must be false so fresh launches never silently modify registry")
	}
	if strings.TrimSpace(cfg.YunxiaoEndpoint) != "" {
		t.Fatalf("DefaultSettings().YunxiaoEndpoint must be empty on clean installs, got %q", cfg.YunxiaoEndpoint)
	}
	if sources.IsSourceConfigured(cfg, "dida365") {
		t.Fatal("dida365 with empty token on default SaaS endpoint must report unconfigured")
	}

	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	reg := agents.NewRegistry()
	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), reg, nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)

	// 1. SyncSources on a virgin DB with no credentials must NOT fail or return error strings for unconfigured sources.
	syncSt := sched.SyncSources(ctx)
	for _, s := range syncSt {
		if s.ID == "dida365" && !s.Unconfigured {
			t.Fatalf("expected unconfigured dida365 on virgin machine, got %+v", s)
		}
	}

	// 2. Built-in automation templates must NOT hardcode StationOrca when Orca is not online.
	tpls := sched.ListAutomationTemplates()
	if len(tpls) == 0 {
		t.Fatal("expected built-in automation templates")
	}
	for _, tpl := range tpls {
		if tpl.Rule.StationID == domain.StationOrca {
			t.Fatalf("automation template %q must not hardcode StationOrca on a clean PC", tpl.ID)
		}
	}

	// 3. Disabling BOTH CloudAIStation and CLIStations with 0 custom agents must auto-preserve CloudAIStation (no 0-station lockout).
	badCfg := domain.DefaultSettings()
	f := domain.FeatureFlags{CloudAIStation: false, CLIStations: false}
	badCfg.Features = &f
	rawPayload, _ := json.Marshal(badCfg)
	if _, err := svc.Call(ctx, "saveSettings", rawPayload); err != nil {
		t.Fatalf("saveSettings failed: %v", err)
	}
	saved, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if !saved.EffectiveFeatures().CloudAIStation {
		t.Fatal("saveSettings must guard against 0-station lockout by keeping CloudAIStation enabled")
	}
}

// TestFreshInstallRealBrowser simulates a brand-new stranger launching StarHelm on a virgin PC
// (zero Dida365, zero DingTalk, zero Yunxiao, zero CLIs, zero API keys) inside a real Chromium/Edge browser.
func TestFreshInstallRealBrowser(t *testing.T) {
	driverPath := strings.TrimSpace(os.Getenv("STARHELM_FRESH_E2E_DRIVER"))
	if driverPath == "" {
		t.Skip("STARHELM_FRESH_E2E_DRIVER not set")
	}
	if _, err := os.Stat(driverPath); err != nil {
		t.Skipf("Fresh-Install E2E driver script not present at %s", driverPath)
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
	sched.RefreshCustomStationsFast(ctx)
	svc := NewService(st, sched, nil, nil, true)

	// Force pure virgin-PC snapshot overlay (zero local CLIs, zero Dida/Yunxiao/DingTalk installed) so this test
	// behaves identically even when run on a developer's own machine that happens to have Claude/Orca/dws installed!
	sanitizeVirginSnapshot := func(res any) any {
		snap, ok := res.(domain.Snapshot)
		if !ok {
			if ptr, ok2 := res.(*domain.Snapshot); ok2 && ptr != nil {
				snap = *ptr
			} else {
				return res
			}
		}
		for i := range snap.Stations {
			snap.Stations[i].Ready = false
			snap.Stations[i].Reason = "尚未安装或配置"
		}
		snap.Sources = []domain.SourceStatus{
			{ID: "dida365", Name: "滴答清单", Ready: false, Unconfigured: true, Detail: "未接入（可选，可在「设置 → 滴答清单」按需授权）"},
			{ID: "yunxiao", Name: "云效工作项", Ready: false, Unconfigured: true, Detail: "未接入（可选，如需同步云效可在「设置 → 云效」填写端点）"},
			{ID: "dingtalk_t3", Name: "钉钉消息直收", Ready: false, Unconfigured: true, Detail: "未接入（可选，如需直收钉钉消息可在「设置 → 钉钉」一键安装）"},
		}
		snap.DWSStatus = &domain.DWSStatus{Ready: false, Path: "", NeedsAuth: false}
		return snap
	}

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
		res, err := svc.Call(r.Context(), req.Action, req.Payload)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error()})
			return
		}
		res = sanitizeVirginSnapshot(res)
		_ = json.NewEncoder(w).Encode(map[string]any{"result": res})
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
	t.Logf("Fresh Install E2E output:\n%s", string(out))
	if err != nil {
		t.Fatalf("Fresh Install Real Browser E2E failed: %v", err)
	}
}
