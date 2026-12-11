package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/codereview"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestCodeReviewRPCAndFeatureToggleDefaultOff(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	crMgr := codereview.NewManager(codereview.Options{
		Store:      st,
		StationsFn: sched.StationProbesSnapshot,
	})
	defer crMgr.Close()
	sched.SetCodeReviewStatsProvider(crMgr.SummaryStats)

	svc := NewService(st, sched, nil, nil, true)
	svc.SetCodeReviewManager(crMgr)

	// 1. Fresh RoleDev snapshot MUST have CodeReview OFF by default!
	snapAny, err := svc.Call(ctx, "snapshot", nil)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	snap := snapAny.(domain.Snapshot)
	if snap.Settings.EffectiveFeatures().CodeReview {
		t.Fatalf("expected CodeReview default OFF even in RoleDev")
	}
	if snap.CodeReviewStats == nil || snap.CodeReviewStats.Enabled {
		t.Fatalf("expected CodeReviewStats.Enabled=false by default, got %+v", snap.CodeReviewStats)
	}

	// 2. Enable CodeReview via saveSettings -> EnabledAt stamped & stats.Enabled=true!
	cfg := snap.Settings
	f := cfg.EffectiveFeatures()
	f.CodeReview = true
	cfg.Features = &f
	cr := domain.DefaultCodeReviewConfig()
	cr.MaxConcurrency = 3
	cr.WritebackMode = domain.CRWritebackSemiAuto
	cfg.CodeReview = &cr
	rawCfg, _ := json.Marshal(cfg)
	savedAny, err := svc.Call(ctx, "saveSettings", rawCfg)
	if err != nil {
		t.Fatalf("saveSettings: %v", err)
	}
	savedSnap := savedAny.(domain.Snapshot)
	if !savedSnap.Settings.EffectiveFeatures().CodeReview {
		t.Fatalf("expected CodeReview enabled after saveSettings")
	}
	if savedSnap.Settings.CodeReview == nil || savedSnap.Settings.CodeReview.MaxConcurrency != 3 || savedSnap.Settings.CodeReview.EnabledAt == "" {
		t.Fatalf("expected normalized CodeReviewConfig with EnabledAt, got %+v", savedSnap.Settings.CodeReview)
	}
	if savedSnap.CodeReviewStats == nil || !savedSnap.CodeReviewStats.Enabled || savedSnap.CodeReviewStats.MaxConcurrency != 3 {
		t.Fatalf("expected CodeReviewStats enabled with maxConcurrency=3, got %+v", savedSnap.CodeReviewStats)
	}

	// 3. Seed an item, test listCodeReviews, saveCodeReviewDraft, addCodeReviewRule, dismissCodeReview, deleteCodeReview.
	now := time.Now().UTC()
	_ = st.UpsertCodeReview(ctx, domain.CodeReviewItem{
		ID: "cr_rpc_1", RepoID: "r1", RepoName: "bffoona", LocalID: "245",
		Title: "title 字段改动", DisplayTitle: "评审 bffoona #245：title 字段改动",
		Status: domain.CRStatusAwaitingConfirm, Verdict: "issues", Summary: "原摘要",
		CreatedAt: now, UpdatedAt: now,
	})
	if _, err := svc.Call(ctx, "saveCodeReviewDraft", json.RawMessage(`{"id":"cr_rpc_1","summary":"修改后的自然意见"}`)); err != nil {
		t.Fatalf("saveCodeReviewDraft: %v", err)
	}
	if _, err := svc.Call(ctx, "addCodeReviewRule", json.RawMessage(`{"repoKey":"bffoona","ruleLine":"忽略 Lombok 注解顺序"}`)); err != nil {
		t.Fatalf("addCodeReviewRule: %v", err)
	}
	cfgAfter, _ := st.LoadSettings(ctx)
	if !strings.Contains(cfgAfter.EffectiveCodeReviewConfig().RepoRules["bffoona"], "Lombok") {
		t.Fatalf("expected repo rule persisted, got %+v", cfgAfter.EffectiveCodeReviewConfig().RepoRules)
	}
	if _, err := svc.Call(ctx, "dismissCodeReview", json.RawMessage(`{"id":"cr_rpc_1"}`)); err != nil {
		t.Fatalf("dismissCodeReview: %v", err)
	}
	got, _ := st.GetCodeReview(ctx, "cr_rpc_1")
	if got == nil || got.Status != domain.CRStatusSkipped || got.Summary != "修改后的自然意见" {
		t.Fatalf("unexpected item after draft+dismiss: %+v", got)
	}
	if _, err := svc.Call(ctx, "deleteCodeReview", json.RawMessage(`{"id":"cr_rpc_1"}`)); err != nil {
		t.Fatalf("deleteCodeReview: %v", err)
	}
	if got2, _ := st.GetCodeReview(ctx, "cr_rpc_1"); got2 != nil {
		t.Fatalf("expected item deleted")
	}
}

// TestServeIsolatedCodeReviewUI launches an isolated temporary HTTP server serving the real ui/
// assets + real app.Service RPC bridge for browser E2E verification.
// Run with: STARHELM_UI_E2E_SERVE=1 go test -v -count=1 -run TestServeIsolatedCodeReviewUI ./internal/app/...
func TestServeIsolatedCodeReviewUI(t *testing.T) {
	if os.Getenv("STARHELM_UI_E2E_SERVE") != "1" {
		t.Skip("set STARHELM_UI_E2E_SERVE=1 to serve isolated UI verification harness")
	}
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg := domain.DefaultSettings()
	cfg.OnboardingCompleted = true
	cfg.RoleProfile = domain.RoleDev
	f := domain.FeaturesForRole(domain.RoleDev)
	cfg.Features = &f // CodeReview = false initially!
	cfg.Repos = []domain.RepoEntry{
		{Name: "bffoona", Path: `D:\赢他科技\bffoona`, IsGit: true},
		{Name: "community", Path: `D:\赢他科技\community`, IsGit: true},
	}
	_ = st.SaveSettings(ctx, cfg)

	now := time.Now().UTC()
	tRev := now.Add(-3 * time.Minute)
	_ = st.UpsertCodeReview(ctx, domain.CodeReviewItem{
		ID:                   "cr_ui_245",
		OrgID:                "6290409a11fc0f0c9e2a191d",
		RepoID:               "7669208",
		RepoName:             "bffoona",
		LocalID:              "245",
		Title:                "feat(work): 成品列表返回 title 与 updated_at 并支持覆盖索引在线迁移 (WTFP-1765)",
		DisplayTitle:         "评审 bffoona #245：feat(work): 成品列表返回 title 与 updated_at 并支持覆盖索引在线迁移 (WTFP-1765)",
		URL:                  "https://codeup.aliyun.com/6290409a11fc0f0c9e2a191d/app/bffoona/change/245",
		AuthorName:           "曹胜东",
		SourceBranch:         "feat/wtfp-1765-work-list-title-and-time",
		TargetBranch:         "main",
		MRState:              "opened",
		HeadCommitSHA:        "7762333fb836f157f9aa600fb55ce2d23550efec",
		PatchSetCount:        2,
		ChangedFiles:         3,
		AddedLines:           128,
		DeletedLines:         14,
		LinkedWorkitemSerial: "WTFP-1765",
		Status:               domain.CRStatusAwaitingConfirm,
		Verdict:              "issues",
		HighRisk:             true,
		RiskFlags:            []string{"目标分支受保护 (main)", "涉及敏感路径 (.sql: V20261211__work_list_title_index.sql)"},
		Engine:               "Claude Code",
		InspectedLocalRepo:   "bffoona",
		DurationMs:           24300,
		Summary:              "覆盖索引和 1176/1054 精准降级思路很稳，有 2 处细节建议确认下再合。",
		WritebackNote:        "仅本地生成评审报告，核对后可一键提交到云效。",
		ReviewRound:          2,
		LastReviewedAt:       &tRev,
		Files: []domain.CodeReviewDiffFileStat{
			{Path: "db/V20261211__work_list_title_index.sql", NewFile: true, Added: 42, DeletedLn: 0},
			{Path: "bffoona-core/src/main/java/com/yingta/bffoona/core/work/DefaultAppWorkService.java", Added: 64, DeletedLn: 10},
			{Path: "bffoona-core/src/main/java/com/yingta/bffoona/core/work/WorkTitleNormalizer.java", NewFile: true, Added: 22, DeletedLn: 4},
		},
		DiffPreview: "=== FILE: bffoona-core/src/main/java/com/yingta/bffoona/core/work/DefaultAppWorkService.java (+64 / -10) ===\n@@ -118,4 +118,9 @@\nL118:  public List<WorkHeaderListItem> listHeaderItems(Long accountId) {\nL119: +    if (indexReady.get()) {\nL120: +        try { return mapper.listHeadersWithTitle(accountId); }\nL121: +        catch (DataAccessException ex) { return fallbackHeaders(accountId, ex); }\nL122: +    }\nL123:      return mapper.listHeaders(accountId);\n",
		Findings: []domain.CodeReviewFinding{
			{
				ID:          "f_1",
				Severity:    "blocker",
				FilePath:    "bffoona-core/src/main/java/com/yingta/bffoona/core/work/DefaultAppWorkService.java",
				Line:        121,
				Title:       "降级分支未把 indexReady 重置并刷新负缓存窗口",
				Detail:      "热回滚删索引后如果每次请求都先走 FORCE INDEX 抛 1176 再 catch，高并发下会产生大量无效错误日志。",
				Suggestion:  "命中 MySQL 1176/1054 时同步置 indexReady=false 并写 60s 负缓存截止时间。",
				Included:    true,
				InlineValid: true,
			},
			{
				ID:          "f_2",
				Severity:    "suggestion",
				FilePath:    "db/V20261211__work_list_title_index.sql",
				Line:        28,
				Title:       "回滚脚本建议显式恢复会话 lock_wait_timeout",
				Detail:      "执行完 ALTER TABLE 后恢复默认超时，避免连接复用影响后续查询。",
				Suggestion:  "末尾补充 SET SESSION lock_wait_timeout = DEFAULT;",
				Included:    true,
				InlineValid: false,
			},
		},
		History: []domain.CodeReviewRoundRecord{
			{
				Round:       1,
				CommitSHA:   "d0892bcd",
				Verdict:     "issues",
				Summary:     "第 1 轮发现 emoji 截断按 char 会拆坏代理对，需要改按码点截断。",
				SubmittedAs: "COMMENT_ONLY",
				ReviewedAt:  now.Add(-40 * time.Minute),
			},
		},
		CreatedAt: now.Add(-1 * time.Hour),
		UpdatedAt: now,
	})
	_ = st.UpsertCodeReview(ctx, domain.CodeReviewItem{
		ID:            "cr_ui_242",
		RepoID:        "7669209",
		RepoName:      "community",
		LocalID:       "242",
		Title:         "fix(recsys): 活动标签透传 tag_id 参数与空池兜底",
		DisplayTitle:  "评审 community #242：fix(recsys): 活动标签透传 tag_id 参数与空池兜底",
		AuthorName:    "郭奕晗",
		SourceBranch:  "fix/activity-tag-recsys",
		TargetBranch:  "test",
		MRState:       "opened",
		ChangedFiles:  2,
		AddedLines:    36,
		DeletedLines:  4,
		Status:        domain.CRStatusPassed,
		Verdict:       "pass",
		Engine:        "Antigravity",
		DurationMs:    14200,
		Summary:       "改动清晰，活动标签过滤和空池兜底都没问题，已自动通过。",
		WritebackNote: "已提交云效评审通过（PASS）。",
		ReviewRound:   1,
		CreatedAt:     now.Add(-2 * time.Hour),
		UpdatedAt:     now.Add(-15 * time.Minute),
	})

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	crMgr := codereview.NewManager(codereview.Options{Store: st, StationsFn: sched.StationProbesSnapshot})
	defer crMgr.Close()
	sched.SetCodeReviewStatsProvider(crMgr.SummaryStats)
	svc := NewService(st, sched, nil, nil, true)
	svc.SetCodeReviewManager(crMgr)

	uiDir := filepath.Clean(filepath.Join("..", "..", "ui"))
	mux := http.NewServeMux()
	mux.HandleFunc("/rpc", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Action  string          `json:"action"`
			Payload json.RawMessage `json:"payload"`
		}
		_ = json.Unmarshal(body, &req)
		res, callErr := svc.Call(r.Context(), req.Action, req.Payload)
		w.Header().Set("Content-Type", "application/json")
		if callErr != nil {
			w.WriteHeader(400)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": callErr.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": res})
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			b, rErr := os.ReadFile(filepath.Join(uiDir, "index.html"))
			if rErr != nil {
				http.Error(w, rErr.Error(), 500)
				return
			}
			shim := `<script>window.starhelmCall=async function(action,payload){const r=await fetch('/rpc',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({action,payload})});const d=await r.json();if(!r.ok)throw new Error(d.error||'RPC failed');return d.result;};</script>`
			out := strings.Replace(string(b), `<script src="app.js"></script>`, shim+"\n<script src=\"app.js\"></script>", 1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(out))
			return
		}
		http.FileServer(http.Dir(uiDir)).ServeHTTP(w, r)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	urlStr := "http://" + ln.Addr().String()
	fmt.Printf("UI_E2E_URL=%s\n", urlStr)
	if outFile := os.Getenv("STARHELM_UI_E2E_URL_FILE"); outFile != "" {
		_ = os.WriteFile(outFile, []byte(urlStr), 0o644)
	}
	srv := &http.Server{Handler: mux}
	go func() {
		time.Sleep(45 * time.Second)
		_ = srv.Close()
	}()
	_ = srv.Serve(ln)
}
