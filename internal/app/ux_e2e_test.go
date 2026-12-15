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
	mux.HandleFunc("/e2e/seed-codereview", func(w http.ResponseWriter, r *http.Request) {
		now := time.Now().UTC()
		cfg, _ := st.LoadSettings(ctx)
		if cfg.Features == nil {
			f := domain.FeaturesForRole(cfg.RoleProfile)
			cfg.Features = &f
		}
		cfg.Features.CodeReview = true
		if cfg.CodeReview == nil {
			def := domain.DefaultCodeReviewConfig()
			cfg.CodeReview = &def
		}
		cfg.CodeReview.MaxConcurrency = 3
		cfg.CodeReview.WritebackMode = domain.CRWritebackLocalOnly
		cfg.CodeReview.CommentFormat = domain.CRCommentFormatInlineAndSummary
		_ = st.SaveSettings(ctx, cfg)
		tReviewed1 := now.Add(-4 * time.Minute)
		tStarted2 := now.Add(-24 * time.Second)
		tReviewed3 := now.Add(-28 * time.Minute)

		diffPreview := strings.Join([]string{
			"=== FILE: internal/service/topic_post_service.go (+48 / -12) ===",
			"@@ -114,9 +114,18 @@ func (s *TopicPostService) ListTopicPosts(ctx context.Context, req *ListTopicPos",
			"L114:  func (s *TopicPostService) ListTopicPosts(ctx context.Context, req *ListTopicPostsReq) (*ListTopicPostsResp, error) {",
			"L115: +    if req.PageSize <= 0 {",
			"L116: +        req.PageSize = 50",
			"L117: +    }",
			"     -    rows, err := s.repo.QueryAllByTopic(ctx, req.TopicID)",
			"L118: +    rows, err := s.repo.QueryPageByTopic(ctx, req.TopicID, req.Status, req.HotMin, req.Page, req.PageSize)",
			"L119: +    if err != nil {",
			"L120: +        return nil, fmt.Errorf(\"query topic posts: %w\", err)",
			"L121: +    }",
			"L122: +    exportURL, _ := s.exporter.BuildCSV(ctx, rows)",
			"L123:      return &ListTopicPostsResp{Items: rows, ExportURL: exportURL}, nil",
			"L124:  }",
			"=== FILE: migrations/20261215_add_topic_post_idx.sql (+6 / -0) [新增] ===",
			"@@ -0,0 +1,6 @@",
			"L1: +ALTER TABLE topic_post_rel",
			"L2: +  ADD INDEX idx_topic_status_hot (topic_id, status, hot_score DESC);",
			"L3: +-- 注意：生产环境表行数约 1800 万，需确认在线 DDL 参数",
			"=== FILE: internal/handler/topic_admin_handler.go (+22 / -4) ===",
			"@@ -40,6 +40,12 @@ func (h *TopicAdminHandler) HandleListPosts(c *gin.Context) {",
			"L40:  func (h *TopicAdminHandler) HandleListPosts(c *gin.Context) {",
			"L41: +    var req ListTopicPostsReq",
			"L42: +    if err := c.ShouldBindQuery(&req); err != nil {",
			"L43: +        c.JSON(400, gin.H{\"code\": 40001, \"msg\": err.Error()})",
			"L44: +        return",
			"L45: +    }",
			"L46:      resp, err := h.svc.ListTopicPosts(c.Request.Context(), &req)",
		}, "\n")

		_ = st.UpsertCodeReview(ctx, domain.CodeReviewItem{
			ID:                   "cr_e2e_1",
			RepoID:               "repo_bffoona",
			RepoName:             "bffoona",
			LocalID:              "248",
			Title:                "feat(topic): 支持话题数据下钻帖子分页查询与 topic_post_rel 联合索引",
			DisplayTitle:         "bffoona #248 feat(topic): 支持话题数据下钻帖子分页查询与 topic_post_rel 联合索引",
			Description:          "### 变更背景\n配合后台话题看板下钻需求（WTFP-2041），新增按状态与热度区间分页查询能力，并补充联合索引消除慢查询。\n\n- 新增 `ListTopicPosts` 分页接口与异步导出\n- 补充 `migrations/20261215_add_topic_post_idx.sql` 联合索引\n- 关联单号：`WTFP-2041`",
			URL:                  "https://codeup.aliyun.com/org/bffoona/change/248",
			AuthorName:           "曹胜东",
			SourceBranch:         "feat/topic-drilldown-index",
			TargetBranch:         "release/1.4.0",
			HeadCommitSHA:        "9a4c71d2f88b31e0",
			BaseCommitSHA:        "41e8bc002a1d9941",
			PatchSetCount:        2,
			LinkedWorkitemSerial: "WTFP-2041",
			Status:               domain.CRStatusAwaitingConfirm,
			Verdict:              "issues",
			HighRisk:             true,
			RiskFlags:            []string{"目标分支为保护分支 release/1.4.0", "涉及敏感路径: migration / .sql"},
			ChangedFiles:         3,
			AddedLines:           76,
			DeletedLines:         16,
			Engine:               "Codex · gpt-5.4",
			InspectedLocalRepo:   "bffoona",
			DurationMs:           14200,
			Summary:              "整体分页下钻思路清晰，有两处线上风险需要上线前改掉：\n1. `PageSize` 缺上限校验，大参数可直接打满内存与 RDS。\n2. `ALTER TABLE` 未指定 `ALGORITHM=INPLACE, LOCK=NONE`，1800 万行表存在锁表风险。",
			Findings: []domain.CodeReviewFinding{
				{
					ID:          "crf_e2e_1",
					Severity:    "blocker",
					FilePath:    "internal/service/topic_post_service.go",
					Line:        115,
					Title:       "PageSize 未限制上限，存在单次大分页拖垮 RDS 风险",
					Detail:      "当调用方传入 `pageSize=100000` 时，`req.PageSize <= 0` 不会触发兜底，直接透传给 `QueryPageByTopic` 并在 `BuildCSV` 中全量拼装内存。",
					Suggestion:  "在 `ListTopicPosts` 入口增加上限钳制：\n```go\nif req.PageSize > 100 {\n    req.PageSize = 100\n}\n```",
					Included:    true,
					InlineValid: true,
				},
				{
					ID:          "crf_e2e_2",
					Severity:    "blocker",
					FilePath:    "migrations/20261215_add_topic_post_idx.sql",
					Line:        2,
					Title:       "大表加索引未声明在线 DDL 参数，且需走低峰窗口",
					Detail:      "`topic_post_rel` 当前线上约 1800 万行，直接执行 `ADD INDEX` 若退化为 COPY 算法会阻塞写流量。",
					Suggestion:  "显式声明 `ALGORITHM=INPLACE, LOCK=NONE`，并在发布单标注走低峰期或 DMS 无锁变更。",
					Included:    true,
					InlineValid: true,
				},
				{
					ID:          "crf_e2e_3",
					Severity:    "suggestion",
					FilePath:    "internal/service/topic_post_service.go",
					Line:        122,
					Title:       "BuildCSV 错误被静默丢弃，排查导出失败缺少上下文",
					Detail:      "`exportURL, _ := s.exporter.BuildCSV(...)` 忽略了错误返回值，若对象存储签名异常，前端只会拿到空链接而服务端无告警。",
					Suggestion:  "记录 `warn` 日志并附带 `topicId` 与错误原因，或仅在 `req.NeedExport` 为 true 时触发导出。",
					Included:    true,
					InlineValid: true,
				},
			},
			Files: []domain.CodeReviewDiffFileStat{
				{Path: "internal/service/topic_post_service.go", Added: 48, DeletedLn: 12},
				{Path: "migrations/20261215_add_topic_post_idx.sql", NewFile: true, Added: 6, DeletedLn: 0},
				{Path: "internal/handler/topic_admin_handler.go", Added: 22, DeletedLn: 4},
			},
			DiffPreview:    diffPreview,
			ReviewRound:    2,
			LastReviewedAt: &tReviewed1,
			CreatedAt:      now.Add(-45 * time.Minute),
			UpdatedAt:      now.Add(-4 * time.Minute),
			History: []domain.CodeReviewRoundRecord{
				{
					Round:       1,
					CommitSHA:   "7c11e90ab4",
					Verdict:     "issues",
					Summary:     "第 1 轮发现 `QueryAllByTopic` 全表扫描且未做分页限制，已提示改为游标/分页查询并补充索引。",
					SubmittedAs: "COMMENT_ONLY",
					ReviewedAt:  now.Add(-38 * time.Minute),
				},
			},
		})

		_ = st.UpsertCodeReview(ctx, domain.CodeReviewItem{
			ID:               "cr_e2e_2",
			RepoID:           "repo_admin_web",
			RepoName:         "oona-admin-web",
			LocalID:          "112",
			Title:            "feat(topics): 话题数据看板点击下钻帖子列表并接入 CSV 导出",
			DisplayTitle:     "oona-admin-web #112 feat(topics): 话题数据看板点击下钻帖子列表并接入 CSV 导出",
			URL:              "https://codeup.aliyun.com/org/oona-admin-web/change/112",
			AuthorName:       "梁子实",
			SourceBranch:     "feat/topic-export",
			TargetBranch:     "main",
			HeadCommitSHA:    "3bc091fa2e",
			Status:           domain.CRStatusReviewing,
			Stage:            "分析变更批次",
			ProgressText:     "AI 正在分析变更批次 2/3（oona-admin-web）…",
			CompletedBatches: 1,
			TotalBatches:     3,
			StartedAt:        &tStarted2,
			ChangedFiles:     7,
			AddedLines:       318,
			DeletedLines:     44,
			CreatedAt:        now.Add(-2 * time.Minute),
			UpdatedAt:        now.Add(-2 * time.Second),
		})

		_ = st.UpsertCodeReview(ctx, domain.CodeReviewItem{
			ID:             "cr_e2e_3",
			RepoID:         "repo_iot_gw",
			RepoName:       "iot-gateway",
			LocalID:        "89",
			Title:          "fix(mqtt): 断线重连增加指数退避上限与旧连接释放保护",
			DisplayTitle:   "iot-gateway #89 fix(mqtt): 断线重连增加指数退避上限与旧连接释放保护",
			URL:            "https://codeup.aliyun.com/org/iot-gateway/change/89",
			AuthorName:     "李立龙",
			SourceBranch:   "fix/mqtt-reconnect-backoff",
			TargetBranch:   "main",
			HeadCommitSHA:  "f12d84a90c",
			Status:         domain.CRStatusPassed,
			Verdict:        "pass",
			ChangedFiles:   2,
			AddedLines:     42,
			DeletedLines:   11,
			Engine:         "Codex · gpt-5.4",
			DurationMs:     6800,
			Summary:        "指数退避上限和随机抖动清晰，释放旧连接时已处理并发竞态，无阻塞问题，已通过。",
			LastReviewedAt: &tReviewed3,
			CreatedAt:      now.Add(-35 * time.Minute),
			UpdatedAt:      now.Add(-28 * time.Minute),
		})

		broadcast("state:changed", nil)
		broadcast("codereview:changed", nil)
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
