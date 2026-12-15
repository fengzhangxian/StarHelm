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

	mux.HandleFunc("/e2e/seed-four-pillars", func(w http.ResponseWriter, r *http.Request) {
		now := time.Now().UTC()
		// 1. Tasks across Inbox / Running / Review / Done + Release Center staged tasks & active deploy pipeline
		_ = st.SaveTask(ctx, domain.Task{
			ID: "tsk_fp_inbox", Source: domain.SourceYunxiao, ExternalID: "WTFP-3101",
			SourceLabel: "云效 · WTFP-3101", SourceProject: "核心平台", SourceRequester: "张明",
			Title: "订单部分退款支持按比例回滚会员积分并导出明细",
			Description: "### 业务背景\n用户发起部分退款后，需按实退金额比例回滚已发放的会员积分，并在后台导出对账明细 CSV。\n\n- 涉及接口：`/api/v1/orders/refund`、`/api/v1/points/rollback`\n- 需确认边界：积分不足时是否允许扣为负数，以及导出最大行数上限。",
			Priority: 1, DueAt: now.Format("2006-01-02"),
			Status: domain.StatusInbox, CreatedAt: now.Add(-3 * time.Hour), UpdatedAt: now.Add(-2 * time.Minute),
		})
		_ = st.SaveTask(ctx, domain.Task{
			ID: "tsk_fp_review", Source: domain.SourceYunxiao, ExternalID: "WTFP-3102",
			SourceLabel: "云效 · WTFP-3102", SourceProject: "核心平台", SourceRequester: "李雪",
			Title: "优化商品检索分页 SQL 联合索引并补齐单元测试",
			Description: "排查列表查询慢 SQL 并新增联合索引与单测覆盖。",
			RepoPath: `D:\repos\order-service`, RepoLabel: "order-service",
			StationID: domain.StationCloudAI,
			Status: domain.StatusReview, Phase: "待验收",
			Summary: "已补充 `idx_item_cat_status` 联合索引并优化分页查询，P95 延迟从 1.2s 降至 68ms，新增 6 条单测全部通过。",
			WritebackDraft: "已完成索引优化与分页查询改造，测试环境验证通过，P95 降至 68ms。",
			Files: []domain.FileChange{
				{Path: "internal/repo/item_query.go", Add: "+42", Del: "-11"},
				{Path: "migrations/20261216_item_idx.sql", Add: "+5", Del: "-0"},
			},
			Steps: []domain.StepEvent{
				{ID: 1, TaskID: "tsk_fp_review", Kind: "OUT", Title: "分析慢查询执行计划", Raw: "定位到 `ORDER BY hot_score DESC` 未命中组合索引，导致 140 万行全表扫描。", Timestamp: "10:12", CreatedAt: now.Add(-12 * time.Minute)},
				{ID: 2, TaskID: "tsk_fp_review", Kind: "OUT", Title: "完成索引与单测", Raw: "已补充在线 DDL 与分页边界单测，全部通过。", Timestamp: "10:21", CreatedAt: now.Add(-3 * time.Minute)},
			},
			CreatedAt: now.Add(-2 * time.Hour), UpdatedAt: now.Add(-3 * time.Minute),
		})
		_ = st.SaveTask(ctx, domain.Task{
			ID: "tsk_fp_running", Source: domain.SourceLocal, ExternalID: "fp_run_1",
			SourceLabel: "本地", Title: "排查网关弱网下长连接重试雪崩问题",
			Description: "复现断网重连日志并补充指数退避上限。",
			RepoPath: `D:\repos\api-gateway`, RepoLabel: "api-gateway",
			StationID: domain.StationCloudAI,
			Status: domain.StatusRunning, Phase: "正在分析连接池日志",
			Steps: []domain.StepEvent{
				{ID: 3, TaskID: "tsk_fp_running", Kind: "OUT", Title: "读取重连策略源码", Raw: "正在比对 `reconnect_policy.go` 中的退避上限与抖动系数。", Timestamp: "10:23", CreatedAt: now.Add(-1 * time.Minute)},
			},
			QueuedMessages: []domain.QueuedMessage{
				{ID: "qm_1", Text: "排查完后顺手检查下心跳超时是否也缺少随机抖动", CreatedAt: now.Add(-30 * time.Second)},
			},
			CreatedAt: now.Add(-40 * time.Minute), UpdatedAt: now.Add(-20 * time.Second),
		})

		// 2. Release Center staged items (ready + blocked + second batch) + active deploy pipeline with waiting_gate & rollback snapshot
		_ = st.SaveTask(ctx, domain.Task{
			ID: "tsk_fp_rel_1", Source: domain.SourceYunxiao, ExternalID: "WTFP-3201",
			SourceLabel: "云效 · WTFP-3201", SourceProject: "核心平台",
			Title: "支付回调幂等校验升级与对账表索引变更",
			Status: domain.StatusDone, CompletedAt: &now,
			Release: &domain.ReleaseRecord{
				Stage: domain.ReleaseStagePendingProd, Batch: "v1.4.0", VerifiedByUser: true, UpdatedAt: now.Add(-5 * time.Minute),
				Repos: []domain.ReleaseRepoEntry{
					{Name: "order-service", Branch: "release/1.4.0", Commit: "9a4c71d2", MRURL: "https://codeup.example.com/order-service/mr/102"},
					{Name: "admin-web", Branch: "release/1.4.0", Commit: "3bc091fa"},
				},
				Configs:      []string{"Apollo `application`: `payment.idempotent.ttlSec = 86400`"},
				Migrations:   []string{"`ALTER TABLE pay_callback_log ADD UNIQUE INDEX uk_biz_seq (biz_id, seq_no) ALGORITHM=INPLACE, LOCK=NONE;`"},
				VerifyPoints: []string{"验证重复支付回调返回幂等成功不重复入账"},
			},
			CreatedAt: now.Add(-5 * time.Hour), UpdatedAt: now.Add(-5 * time.Minute),
		})
		_ = st.SaveTask(ctx, domain.Task{
			ID: "tsk_fp_rel_2", Source: domain.SourceYunxiao, ExternalID: "WTFP-3202",
			SourceLabel: "云效 · WTFP-3202", SourceProject: "核心平台",
			Title: "优惠券核销并发锁修复",
			Status: domain.StatusReview,
			Release: &domain.ReleaseRecord{
				Stage: domain.ReleaseStagePendingProd, Batch: "v1.4.0", Blocked: true, BlockedReason: "等待测试环境压测报告确认", UpdatedAt: now.Add(-8 * time.Minute),
				Repos: []domain.ReleaseRepoEntry{{Name: "promo-service", Branch: "fix/coupon-lock", Commit: "88ee1204"}},
			},
			CreatedAt: now.Add(-4 * time.Hour), UpdatedAt: now.Add(-8 * time.Minute),
		})
		_ = st.SaveTask(ctx, domain.Task{
			ID: "tsk_fp_rel_3", Source: domain.SourceYunxiao, ExternalID: "WTFP-3203",
			SourceLabel: "云效 · WTFP-3203", SourceProject: "核心平台",
			Title: "消息中心推送限流阈值调优",
			Status: domain.StatusDone, CompletedAt: &now,
			Release: &domain.ReleaseRecord{
				Stage: domain.ReleaseStagePendingProd, Batch: "v1.4.1", VerifiedByUser: true, UpdatedAt: now.Add(-15 * time.Minute),
				Repos:   []domain.ReleaseRepoEntry{{Name: "notify-service", Branch: "release/1.4.1", Commit: "77aa4519"}},
				Configs: []string{"Apollo `notify`: `push.rateLimit.qps = 500`"},
			},
			CreatedAt: now.Add(-3 * time.Hour), UpdatedAt: now.Add(-15 * time.Minute),
		})
		_ = st.SaveTask(ctx, domain.Task{
			ID: "tsk_fp_rel_pipe", Source: domain.SourceLocal, ExternalID: "rel_deploy_fp_1",
			SourceLabel: "生产发布", Title: "【生产发布】v1.4.0 核心支付与管理后台发布执行",
			Status: domain.StatusRunning, Phase: "等待高危 SQL 卡点放行",
			Release: &domain.ReleaseRecord{
				Stage: domain.ReleaseStageNone, DeployMode: "deploy", Batch: "v1.4.0",
				SourceTaskIDs: []string{"tsk_fp_rel_1"}, UpdatedAt: now.Add(-1 * time.Minute),
				PipelineSteps: []domain.ReleasePipelineStep{
					{ID: "step_pre", Kind: "preflight", Title: "核对仓库基线与构建产物", Status: "done"},
					{ID: "step_sql", Kind: "migration", Title: "执行 pay_callback_log 唯一索引变更", Status: "waiting_gate", RequiresGate: true, Detail: "涉及 800 万行核心账务表，请确认低峰窗口后放行"},
					{ID: "step_svc", Kind: "service", Title: "灰度发布 order-service", Status: "pending"},
				},
				RollbackPlan: []domain.ReleaseRollbackEntry{
					{Kind: "service", Name: "order-service", Branch: "release/1.3.9", PrevCommit: "a1b2c3d4"},
					{Kind: "config", Name: "Apollo application", PrevConfigVer: "release-20261214"},
				},
			},
			CreatedAt: now.Add(-10 * time.Minute), UpdatedAt: now.Add(-1 * time.Minute),
		})

		// 3. Automations: 1 active cron rule with rich MD run + active running run, 1 paused failed interval rule
		nextMorning := now.Add(6 * time.Hour)
		_ = st.SaveTask(ctx, domain.Task{
			ID: "auto_tsk_fp_run", Source: domain.SourceLocal, ExternalID: "auto_tsk_fp_run",
			SourceLabel: "自动化", Title: "[自动] 工作日早报与异常巡检",
			Status: domain.StatusRunning, Phase: "正在汇总接口慢查询与错误日志",
			Tags: []string{"自动化", "auto_fp_1"}, CreatedAt: now.Add(-90 * time.Second), UpdatedAt: now.Add(-10 * time.Second),
		})
		_ = st.SaveAutomation(ctx, domain.AutomationRule{
			ID: "auto_fp_1", Name: "工作日早报与异常巡检",
			Description: "每个工作日早上 9 点汇总核心接口错误率、慢查询与待办进展",
			Enabled: true,
			Trigger: domain.AutomationTrigger{Kind: "cron", CronExpr: "0 9 * * 1-5"},
			Prompt: "### 执行目标\n整理 `{{date}}`（{{weekday}}）的核心服务健康巡检简报。\n\n1. 统计昨日 P95 超 300ms 的接口 Top 5\n2. 列出新增告警与未闭环线上问题\n3. 输出清晰 Markdown 摘要",
			StationID: domain.StationCloudAI, PermissionMode: domain.PermReadOnly,
			AutoAccept: true, SkipIfRunning: true, MaxRetainRuns: 30, MaxRetainDays: 14,
			LastStatus: "running", RunCount: 12, NextRunAt: &nextMorning,
			Callbacks: []domain.AutomationCallback{
				{ID: "cb_1", Kind: "notify", Enabled: true, OnStatus: "all"},
			},
			CreatedAt: now.Add(-72 * time.Hour), UpdatedAt: now.Add(-2 * time.Minute),
		})
		_ = st.SaveAutomation(ctx, domain.AutomationRule{
			ID: "auto_fp_2", Name: "每 30 分钟同步外部看板状态",
			Description: "检查外部需求池状态变更并记录偏差",
			Enabled: false,
			Trigger: domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 30},
			Prompt: "比对 `{{date}}` {{time}} 外部看板新增变更并输出差异列表。",
			StationID: domain.StationCloudAI, PermissionMode: domain.PermReadOnly,
			AutoAccept: true, SkipIfRunning: true, MaxRetainRuns: 20, MaxRetainDays: 7,
			LastStatus: "failed", RunCount: 4,
			CreatedAt: now.Add(-48 * time.Hour), UpdatedAt: now.Add(-30 * time.Minute),
		})
		fin1 := now.Add(-23 * time.Hour)
		_ = st.SaveAutomationRun(ctx, domain.AutomationRun{
			ID: "arun_fp_running", AutomationID: "auto_fp_1", AutomationName: "工作日早报与异常巡检",
			TriggerReason: "manual", TaskID: "auto_tsk_fp_run", Status: "running",
			StartedAt: now.Add(-90 * time.Second),
		})
		_ = st.SaveAutomationRun(ctx, domain.AutomationRun{
			ID: "arun_fp_done", AutomationID: "auto_fp_1", AutomationName: "工作日早报与异常巡检",
			TriggerReason: "cron", TaskID: "auto_tsk_fp_old", Status: "completed",
			StartedAt: fin1.Add(-45 * time.Second), FinishedAt: &fin1, DurationSec: 45,
			Summary: "### 2026-12-15 核心巡检摘要\n\n- **接口健康度**：全站 5xx 占比 `0.02%`，无新增 P0 告警\n- **慢查询提醒**：`/api/v1/orders/export` P95 为 `420ms`（建议补充复合索引）\n- **待跟进事项**：`WTFP-3101` 积分回滚口径待产品确认",
			CallbackResults: []domain.AutomationCallbackResult{
				{CallbackID: "cb_1", Kind: "notify", Success: true, Detail: "已推送桌面通知"},
			},
		})
		fin2 := now.Add(-35 * time.Minute)
		_ = st.SaveAutomationRun(ctx, domain.AutomationRun{
			ID: "arun_fp_fail", AutomationID: "auto_fp_2", AutomationName: "每 30 分钟同步外部看板状态",
			TriggerReason: "interval", Status: "failed",
			StartedAt: fin2.Add(-12 * time.Second), FinishedAt: &fin2, DurationSec: 12,
			Error: "外部看板接口返回 HTTP 503，等待稍后重试",
		})

		broadcast("state:changed", nil)
		broadcast("automation:changed", nil)
		w.WriteHeader(http.StatusOK)
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	runCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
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
