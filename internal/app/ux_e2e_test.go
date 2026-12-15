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

// TestUXUpgradesRealBrowser boots a real isolated SQLite + Scheduler + CloudAIRunner + app.Service
// HTTP/SSE server serving the real ui/ assets plus a local mock OpenAI endpoint, and drives all
// 6 UX upgrades end-to-end inside a real Chromium/Edge browser via CDP.
func TestUXUpgradesRealBrowser(t *testing.T) {
	driverPath := strings.TrimSpace(os.Getenv("STARHELM_UX_E2E_DRIVER"))
	if driverPath == "" {
		t.Skip("STARHELM_UX_E2E_DRIVER not set")
	}
	if _, err := os.Stat(driverPath); err != nil {
		t.Skipf("UX E2E driver script not present at %s", driverPath)
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not on PATH")
	}

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "chatcmpl-ux-e2e",
				"choices": []map[string]any{
					{
						"index": 0,
						"message": map[string]any{
							"role":    "assistant",
							"content": "### 圣诞季活动待办清单\n\n1. **运营同学（今日下班前）**：汇总 3 版标题候选发群投票\n2. **设计同学（明早 10:00）**：提交主视觉海报初稿\n3. **测试同学（周四下午）**：走查活动专题页链接\n\n**建议群回复**：收到！运营侧今日下班前先发 3 版标题候选供大家投票，后续按设计明早 10 点初稿、测试周四下午走查推进。",
						},
						"finish_reason": "stop",
					},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer mockLLM.Close()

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
	mux.HandleFunc("/e2e/seed-banner-tasks", func(w http.ResponseWriter, r *http.Request) {
		now := time.Now().UTC()
		_ = st.SaveTask(ctx, domain.Task{
			ID: "tsk_b_info", Source: domain.SourceLocal, ExternalID: "b_info", SourceLabel: "来源同步",
			Title: "信息横幅测试", Status: domain.StatusInbox, SourceChanged: true,
			SourceUpdateMsg: "来源有新进展：描述已修改", CreatedAt: now, UpdatedAt: now,
		})
		_ = st.SaveTask(ctx, domain.Task{
			ID: "tsk_b_danger", Source: domain.SourceLocal, ExternalID: "b_danger", SourceLabel: "来源同步",
			Title: "危险横幅测试", Status: domain.StatusInbox, SourceChanged: true,
			SourceUpdateMsg: "来源任务已被删除或取消", CreatedAt: now, UpdatedAt: now,
		})
		broadcast("state:changed", nil)
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/e2e/seed-split-tasks", func(w http.ResponseWriter, r *http.Request) {
		now := time.Now().UTC()
		_ = st.SaveTask(ctx, domain.Task{
			ID: "tsk_yx_split_1", Source: domain.SourceYunxiao, ExternalID: "WTFP-2041",
			SourceLabel: "云效 · WTFP-2041", SourceURL: "https://devops.aliyun.com/projex/project/oona/workitem/WTFP-2041",
			SourceProject: "APP & Darwin", Title: "【后台】话题数据下钻帖子列表并新增按热度/状态筛选",
			Description: "支持运营从话题数据看板点击话题直接跳转到对应帖子明细页，支持按发布状态、曝光热度区间、标签筛选，并导出明细 CSV。",
			Status: domain.StatusInbox, CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-5 * time.Minute),
		})
		_ = st.SaveTask(ctx, domain.Task{
			ID: "tsk_yx_split_2", Source: domain.SourceYunxiao, ExternalID: "WTFP-2042",
			SourceLabel: "云效 · WTFP-2042", SourceURL: "https://devops.aliyun.com/projex/project/oona/workitem/WTFP-2042",
			SourceProject: "APP & Darwin", Title: "【服务端】话题下钻帖子查询接口补充索引与慢查询治理",
			Description: "配合后台话题下钻需求，补充 topic_post_rel 联合索引并限制单次查询上限，防止大话题拖慢 RDS。",
			Status: domain.StatusInbox, CreatedAt: now.Add(-90 * time.Minute), UpdatedAt: now.Add(-10 * time.Minute),
		})
		_ = st.SaveTask(ctx, domain.Task{
			ID: "tsk_dt_split_3", Source: domain.SourceDingTalkDida, ExternalID: "dt_9001",
			SourceLabel: "钉钉 · 产品沟通群", SourceProject: "APP & Darwin",
			Title: "社区贴纸原图访问鉴权超时偶发 502 排查",
			Description: "测试反馈弱网下打开贴纸详情页原图偶发 502，需要核查网关超时配置与对象存储签名缓存。",
			Status: domain.StatusInbox, CreatedAt: now.Add(-30 * time.Minute), UpdatedAt: now.Add(-2 * time.Minute),
		})
		broadcast("state:changed", nil)
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "node", driverPath)
	cmd.Env = append(os.Environ(),
		"STARHELM_E2E_URL="+srv.URL,
		"STARHELM_MOCK_LLM_URL="+mockLLM.URL+"/v1",
		"STARHELM_E2E_DIR="+t.TempDir(),
	)
	out, err := cmd.CombinedOutput()
	t.Logf("UX E2E output:\n%s", string(out))
	if err != nil {
		t.Fatalf("UX Real Browser E2E failed: %v", err)
	}
}
