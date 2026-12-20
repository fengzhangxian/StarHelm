package app

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/codereview"
	"starhelm/internal/connect"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/relay"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestConnectDesktopRPCsDefaultOffAndEnable(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)
	connMgr := connect.NewManager(connect.Options{
		Store:  st,
		RPCFn:  svc.Call,
		SnapFn: sched.Snapshot,
	})
	defer connMgr.Close()
	sched.SetConnectStatusProvider(connMgr.Status)
	svc.SetConnectManager(connMgr)

	// 1. Default OFF: pairing rejected cleanly
	res, err := svc.Call(ctx, "getConnectStatus", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("getConnectStatus: %v", err)
	}
	stMap := res.(map[string]any)["status"].(*domain.ConnectStatus)
	if stMap.Enabled {
		t.Fatalf("expected Connect disabled by default")
	}
	if _, err := svc.Call(ctx, "startConnectPairing", json.RawMessage(`{}`)); err == nil {
		t.Fatalf("expected startConnectPairing to fail while Connect is disabled")
	}

	// 2. Enable via saveSettings -> startConnectPairing generates QR PNG data URL!
	cfg, _ := st.LoadSettings(ctx)
	cc := domain.DefaultConnectConfig()
	cc.Enabled = true
	cc.AllowRelay = false
	cc.PreferredPort = 19991
	cfg.Connect = &cc
	rawCfg, _ := json.Marshal(cfg)
	if _, err := svc.Call(ctx, "saveSettings", rawCfg); err != nil {
		t.Fatalf("saveSettings enable connect: %v", err)
	}

	pRes, err := svc.Call(ctx, "startConnectPairing", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("startConnectPairing after enable: %v", err)
	}
	ps := pRes.(map[string]any)["pairing"].(*domain.ConnectPairingSession)
	if !strings.HasPrefix(ps.PairURI, "starhelm://pair?v=1&d=") || !strings.HasPrefix(ps.QRDataURL, "data:image/png;base64,") {
		t.Fatalf("unexpected pairing session: %+v", ps)
	}
}

// TestServeIsolatedConnectUI serves a real isolated StarHelm Desktop + real local Go Relay
// for real Chromium (ego-browser) verification of Settings -> 移动连接.
func TestServeIsolatedConnectUI(t *testing.T) {
	if os.Getenv("STARHELM_CONNECT_UI_E2E") != "1" {
		t.Skip("set STARHELM_CONNECT_UI_E2E=1 to serve isolated Connect UI")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	relaySrv, err := relay.NewServer(relay.ServerConfig{})
	if err != nil {
		t.Fatalf("relay.NewServer: %v", err)
	}
	relayLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("relay listen: %v", err)
	}
	relayHTTP := &http.Server{Handler: relaySrv.Handler()}
	go func() { _ = relayHTTP.Serve(relayLn) }()
	defer relayHTTP.Close()
	relayURL := "http://" + relayLn.Addr().String()

	_, _ = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		s.OnboardingCompleted = true
		s.RoleProfile = domain.RoleDev
		cc := domain.DefaultConnectConfig()
		cc.Enabled = false // Verify default OFF in UI!
		cc.RelayURL = relayURL
		cc.PreferredPort = 19992
		s.Connect = &cc
		return nil
	})

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)
	connMgr := connect.NewManager(connect.Options{
		Store:  st,
		RPCFn:  svc.Call,
		SnapFn: sched.Snapshot,
	})
	defer connMgr.Close()
	go connMgr.RunLoop(ctx)
	sched.SetConnectStatusProvider(connMgr.Status)
	svc.SetConnectManager(connMgr)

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
		p := r.URL.Path
		if p == "/" || p == "/index.html" {
			raw, _ := os.ReadFile(filepath.Join(uiDir, "index.html"))
			shim := `<script>window.starhelmCall=async(a,p)=>{const r=await fetch('/rpc',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({action:a,payload:p||{}})});const d=await r.json();if(!r.ok)throw new Error(d.error||'rpc err');return d.result;};</script>`
			html := strings.Replace(string(raw), "</head>", shim+"</head>", 1)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(html))
			return
		}
		http.FileServer(http.Dir(uiDir)).ServeHTTP(w, r)
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	urlStr := "http://" + ln.Addr().String()
	if f := os.Getenv("STARHELM_CONNECT_UI_URL_FILE"); f != "" {
		_ = os.WriteFile(f, []byte(urlStr), 0o600)
	}
	t.Logf("CONNECT_UI_URL=%s RELAY=%s", urlStr, relayURL)
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	time.Sleep(40 * time.Second)
	_ = srv.Close()
}

// TestFullRealAppServiceMobileE2E exercises EVERY mobile RPC against the REAL app.Service,
// REAL scheduler.Scheduler, REAL codereview.Manager, REAL SQLite store, and REAL Go Relay
// using the actual Expo TypeScript mobile crypto & transport client (ZERO mock RPCs).
func TestFullRealAppServiceMobileE2E(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not found")
	}
	mobileDir := filepath.Clean(filepath.Join("..", "..", "mobile"))
	if _, err := os.Stat(filepath.Join(mobileDir, "node_modules")); err != nil {
		t.Skip("mobile/node_modules not installed")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	relaySrv, err := relay.NewServer(relay.ServerConfig{})
	if err != nil {
		t.Fatalf("relay.NewServer: %v", err)
	}
	relayHTTP := httptest.NewServer(relaySrv.Handler())
	defer relayHTTP.Close()

	now := time.Now().UTC()
	_, _ = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		feats := s.EffectiveFeatures()
		feats.CodeReview = true
		s.Features = &feats
		cc := domain.DefaultConnectConfig()
		cc.Enabled = true
		cc.HostName = "Real-AppService-PC"
		cc.RelayURL = relayHTTP.URL
		cc.AllowLAN = false
		cc.AllowTailscale = false
		cc.AllowRelay = true
		cc.PreferredPort = 19993
		s.Connect = &cc
		return nil
	})

	// Seed real review task & real code review item in SQLite
	_ = st.SaveTask(ctx, domain.Task{
		ID: "task_review_e2e", Source: domain.SourceLocal, ExternalID: "ext_rev_1",
		Title: "验收真实任务", Status: domain.StatusReview, Summary: "已完成实现",
		CreatedAt: now, UpdatedAt: now,
	})
	_ = st.UpsertCodeReview(ctx, domain.CodeReviewItem{
		ID: "cr_real_245", RepoID: "7669208", RepoName: "bffoona", LocalID: "245",
		Title: "feat(work): title 字段改动", DisplayTitle: "评审 bffoona #245",
		Status: domain.CRStatusAwaitingConfirm, Verdict: "pass",
		Summary: "改动清晰，已通过。",
		DiffPreview: "=== FILE: DefaultAppWorkService.java (+10 / -2) ===\nL120: + return title;\n",
		CreatedAt: now, UpdatedAt: now,
	})

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	crMgr := codereview.NewManager(codereview.Options{Store: st, StationsFn: sched.StationProbesSnapshot})
	defer crMgr.Close()
	sched.SetCodeReviewStatsProvider(crMgr.SummaryStats)

	svc := NewService(st, sched, nil, nil, true)
	svc.SetCodeReviewManager(crMgr)
	connMgr := connect.NewManager(connect.Options{
		Store:  st,
		RPCFn:  svc.Call,
		SnapFn: sched.Snapshot,
	})
	defer connMgr.Close()
	go connMgr.RunLoop(ctx)
	sched.SetConnectStatusProvider(connMgr.Status)
	svc.SetConnectManager(connMgr)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if connMgr.Status(ctx).RelayConnected && relaySrv.HostsOnline() == 1 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !connMgr.Status(ctx).RelayConnected {
		t.Fatalf("desktop did not connect to relay in time")
	}

	pairSess, err := connMgr.StartPairingSession(ctx)
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	time.Sleep(120 * time.Millisecond)

	ctrlMux := http.NewServeMux()
	ctrlMux.HandleFunc("/emit", func(w http.ResponseWriter, r *http.Request) {
		connMgr.BroadcastDesktopEvent("task:screen", map[string]any{"taskId": "task_review_e2e", "screen": "frame-old"})
		connMgr.BroadcastDesktopEvent("task:screen", map[string]any{"taskId": "task_review_e2e", "screen": "real-service-ws-frame"})
		w.WriteHeader(http.StatusOK)
	})
	ctrlMux.HandleFunc("/revoke", func(w http.ResponseWriter, r *http.Request) {
		_ = connMgr.RevokeDevice(ctx, r.URL.Query().Get("deviceId"))
		w.WriteHeader(http.StatusOK)
	})
	ctrlSrv := httptest.NewServer(ctrlMux)
	defer ctrlSrv.Close()

	cmd := exec.CommandContext(ctx, "node", "--experimental-strip-types", filepath.Join("tests", "full_real_service_e2e.ts"))
	cmd.Dir = mobileDir
	cmd.Env = append(os.Environ(),
		"STARHELM_E2E_PAIR_URI="+pairSess.PairURI,
		"STARHELM_E2E_RELAY_URL="+relayHTTP.URL,
		"STARHELM_E2E_CTRL_URL="+ctrlSrv.URL,
	)
	out, err := cmd.CombinedOutput()
	t.Logf("Full Real-Service E2E output:\n%s", string(out))
	if err != nil || !strings.Contains(string(out), "REAL_SERVICE_FULL_E2E_PASS") {
		t.Fatalf("TestFullRealAppServiceMobileE2E failed: %v", err)
	}
}

// TestServeFullMobileAndDesktopUI serves the real Expo Mobile Web bundle alongside a real local
// Go Relay + real Go Desktop app.Service for real Chromium (ego-browser) mobile UI verification.
func TestServeFullMobileAndDesktopUI(t *testing.T) {
	if os.Getenv("STARHELM_MOBILE_UI_E2E") != "1" {
		t.Skip("set STARHELM_MOBILE_UI_E2E=1 to serve mobile UI E2E")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	relaySrv, err := relay.NewServer(relay.ServerConfig{})
	if err != nil {
		t.Fatalf("relay.NewServer: %v", err)
	}
	relayLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("relay listen: %v", err)
	}
	relayHTTP := &http.Server{Handler: relaySrv.Handler()}
	go func() { _ = relayHTTP.Serve(relayLn) }()
	defer relayHTTP.Close()
	relayURL := "http://" + relayLn.Addr().String()

	now := time.Now().UTC()
	_, _ = st.UpdateSettings(ctx, func(s *domain.AppSettings) error {
		feats := s.EffectiveFeatures()
		feats.CodeReview = true
		s.Features = &feats
		s.Repos = []domain.RepoEntry{{Name: "bffoona", Path: "D:/赢他科技/bffoona", IsGit: true}}
		cc := domain.DefaultConnectConfig()
		cc.Enabled = true
		cc.AllowLAN = false
		cc.AllowTailscale = false
		cc.AllowRelay = true
		cc.HostName = "公司研发主力机"
		cc.RelayURL = relayURL
		cc.PreferredPort = 19994
		s.Connect = &cc
		return nil
	})

	_ = st.SaveTask(ctx, domain.Task{
		ID: "mob_t_inbox", Source: domain.SourceYunxiao, ExternalID: "yx_1", SourceLabel: "云效 · 需求",
		Title: "实现移动端任务派发与端到端加密", Status: domain.StatusInbox, RepoLabel: "starhelm",
		CreatedAt: now, UpdatedAt: now,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "mob_t_review", Source: domain.SourceLocal, ExternalID: "loc_2", SourceLabel: "本地任务",
		Title: "优化 bffoona 覆盖索引迁移脚本", Status: domain.StatusReview, RepoLabel: "bffoona",
		Description: "### 改造目标\n- 为 `work_design` 增加联合覆盖索引 `(account_id, updated_at)`\n- 兼容热回滚时 **MySQL 1176** 自动降级\n\n> 要求不锁表、支持幂等重跑。",
		Summary: "## 交付摘要\n已完成 SQL 迁移脚本与单飞探测降级：\n- [x] 新增 `V20261211__idx_work_design.sql`\n- [x] `DefaultAppWorkService` 补齐 60s 负缓存\n- [x] 单测与集成验证全部通过",
		Steps: []domain.StepEvent{
			{ID: 1, Timestamp: "01:12:04", Kind: "THINK", Title: "分析 `DefaultAppWorkService.listHeaders` 查询路径，确认回表瓶颈。"},
			{ID: 2, Timestamp: "01:12:18", Kind: "TOOL", Title: "更新 `DefaultAppWorkService.java` 增加索引探测与 60s 负缓存", Diff: "@@ -118,4 +118,7 @@\n- return mapper.listHeaders(accountId);\n+ if (indexReady) {\n+   return mapper.listHeadersWithTitle(accountId);\n+ }\n+ return mapper.listHeadersFallback(accountId);"},
			{ID: 3, Timestamp: "01:12:41", Kind: "CMD", Title: "运行 `mvn test -Dtest=DefaultAppWorkServiceTest` — **12/12 PASS**"},
		},
		CreatedAt: now, UpdatedAt: now,
	})
	_, _ = st.AppendStep(ctx, domain.StepEvent{TaskID: "mob_t_review", RunID: "r1", Timestamp: "01:12:04", Kind: "THINK", Title: "分析 `DefaultAppWorkService.listHeaders` 查询路径，确认回表瓶颈。"})
	_, _ = st.AppendStep(ctx, domain.StepEvent{TaskID: "mob_t_review", RunID: "r1", Timestamp: "01:12:18", Kind: "TOOL", Title: "更新 `DefaultAppWorkService.java` 增加索引探测与 60s 负缓存", Diff: "@@ -118,4 +118,7 @@\n- return mapper.listHeaders(accountId);\n+ if (indexReady) {\n+   return mapper.listHeadersWithTitle(accountId);\n+ }\n+ return mapper.listHeadersFallback(accountId);"})
	_, _ = st.AppendStep(ctx, domain.StepEvent{TaskID: "mob_t_review", RunID: "r1", Timestamp: "01:12:41", Kind: "CMD", Title: "运行 `mvn test -Dtest=DefaultAppWorkServiceTest` — **12/12 PASS**"})
	_ = st.UpsertCodeReview(ctx, domain.CodeReviewItem{
		ID: "cr_mob_245", RepoID: "7669208", RepoName: "bffoona", LocalID: "245",
		Title: "feat(work): 成品列表返回 title 与 updated_at (WTFP-1765)",
		DisplayTitle: "评审 bffoona #245", AuthorName: "曹胜东", TargetBranch: "main",
		Status: domain.CRStatusAwaitingConfirm, Verdict: "issues", HighRisk: true,
		RiskFlags: []string{"目标分支受保护 (main)", "涉及敏感路径 (.sql)"},
		ChangedFiles: 3, AddedLines: 128, DeletedLines: 14,
		Summary: "整体改动清晰，有 1 处负缓存窗口细节建议确认。",
		DiffPreview: "=== FILE: DefaultAppWorkService.java (+64 / -10) ===\nL120: + return mapper.listHeadersWithTitle(accountId);\n",
		Findings: []domain.CodeReviewFinding{
			{ID: "mf1", Severity: "blocker", FilePath: "DefaultAppWorkService.java", Line: 120, Title: "1176 降级未重置 indexReady", Detail: "热回滚删索引后应立即写 60s 负缓存", Suggestion: "同步置 indexReady=false", Included: true, InlineValid: true},
		},
		CreatedAt: now, UpdatedAt: now,
	})

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	crMgr := codereview.NewManager(codereview.Options{Store: st, StationsFn: sched.StationProbesSnapshot})
	defer crMgr.Close()
	sched.SetCodeReviewStatsProvider(crMgr.SummaryStats)
	svc := NewService(st, sched, nil, nil, true)
	svc.SetCodeReviewManager(crMgr)
	connMgr := connect.NewManager(connect.Options{Store: st, RPCFn: svc.Call, SnapFn: sched.Snapshot})
	defer connMgr.Close()
	go connMgr.RunLoop(ctx)
	sched.SetConnectStatusProvider(connMgr.Status)
	svc.SetConnectManager(connMgr)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if connMgr.Status(ctx).RelayConnected && relaySrv.HostsOnline() == 1 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	pairSess, err := connMgr.StartPairingSession(ctx)
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	time.Sleep(120 * time.Millisecond)

	distDir := filepath.Clean(filepath.Join("..", "..", "mobile", "dist"))
	mobLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("mobile web listen: %v", err)
	}
	defer mobLn.Close()
	mobSrv := &http.Server{Handler: http.FileServer(http.Dir(distDir))}
	go func() { _ = mobSrv.Serve(mobLn) }()
	defer mobSrv.Close()

	info, _ := json.Marshal(map[string]string{
		"mobileUrl": "http://" + mobLn.Addr().String(),
		"pairUri":   pairSess.PairURI,
		"relayUrl":  relayURL,
	})
	if f := os.Getenv("STARHELM_MOBILE_UI_INFO_FILE"); f != "" {
		_ = os.WriteFile(f, info, 0o600)
	}
	t.Logf("MOBILE_UI_READY %s", string(info))
	time.Sleep(75 * time.Second)
}

func TestPreviewLocalFileAndImageRPCs(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)

	workDir := t.TempDir()
	htmlPath := filepath.Join(workDir, "report.html")
	mdPath := filepath.Join(workDir, "notes.md")
	goPath := filepath.Join(workDir, "main.go")
	pngPath := filepath.Join(workDir, "shot.png")
	exePath := filepath.Join(workDir, "evil.exe")

	_ = os.WriteFile(htmlPath, []byte("<!doctype html><html><body><h1>Hello</h1></body></html>"), 0o644)
	_ = os.WriteFile(mdPath, []byte("# 标题\n\n- **要点**"), 0o644)
	_ = os.WriteFile(goPath, []byte("package main\nfunc main() {}\n"), 0o644)
	// Minimal valid 1x1 PNG
	pngBytes := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A, 0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4,
		0x89, 0x00, 0x00, 0x00, 0x0A, 0x49, 0x44, 0x41, 0x54, 0x78, 0x9C, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00, 0x00, 0x00, 0x00, 0x49, 0x45, 0x4E, 0x44, 0xAE,
		0x42, 0x60, 0x82,
	}
	_ = os.WriteFile(pngPath, pngBytes, 0o644)
	_ = os.WriteFile(exePath, []byte("MZ"), 0o644)

	// 1. HTML preview
	rawHTML, _ := json.Marshal(map[string]any{"path": htmlPath})
	resHTML, err := svc.Call(ctx, "previewLocalFile", rawHTML)
	if err != nil {
		t.Fatalf("previewLocalFile html: %v", err)
	}
	mHTML := resHTML.(map[string]any)
	if mHTML["kind"] != "html" || !strings.Contains(mHTML["content"].(string), "<h1>Hello</h1>") {
		t.Fatalf("unexpected html preview: %+v", mHTML)
	}

	// 2. Markdown preview
	rawMD, _ := json.Marshal(map[string]any{"path": mdPath})
	resMD, err := svc.Call(ctx, "previewLocalFile", rawMD)
	if err != nil {
		t.Fatalf("previewLocalFile md: %v", err)
	}
	mMD := resMD.(map[string]any)
	if mMD["kind"] != "markdown" || !strings.Contains(mMD["content"].(string), "**要点**") {
		t.Fatalf("unexpected md preview: %+v", mMD)
	}

	// 3. Code preview
	rawGo, _ := json.Marshal(map[string]any{"path": goPath})
	resGo, err := svc.Call(ctx, "previewLocalFile", rawGo)
	if err != nil {
		t.Fatalf("previewLocalFile go: %v", err)
	}
	mGo := resGo.(map[string]any)
	if mGo["kind"] != "code" || mGo["lang"] != "go" {
		t.Fatalf("unexpected code preview: %+v", mGo)
	}

	// 4. Image preview
	rawPNG, _ := json.Marshal(map[string]any{"path": pngPath})
	resPNG, err := svc.Call(ctx, "previewLocalFile", rawPNG)
	if err != nil {
		t.Fatalf("previewLocalFile png: %v", err)
	}
	mPNG := resPNG.(map[string]any)
	if mPNG["kind"] != "image" || !strings.HasPrefix(mPNG["dataUrl"].(string), "data:image/png;base64,") {
		t.Fatalf("unexpected image preview: %+v", mPNG)
	}

	// 5. Blocked executable rejected
	rawExe, _ := json.Marshal(map[string]any{"path": exePath})
	if _, err := svc.Call(ctx, "previewLocalFile", rawExe); err == nil {
		t.Fatalf("expected .exe preview to be rejected")
	}

	// 6. Mobile RPC allowlist includes preview actions
	for _, act := range []string{"mobile.previewLocalFile", "mobile.previewLocalImage", "mobile.previewInlineImage", "mobile.previewSourceMedia"} {
		if !connect.IsMobileActionAllowed(act) {
			t.Fatalf("expected %s to be allowlisted for mobile", act)
		}
	}

	// 7. Relative images inside a Markdown file resolve via baseDir (including ../, assets/ subfolder, and %20/Chinese URL escapes)
	docDir := filepath.Join(workDir, "docs", "design")
	imgSub := filepath.Join(docDir, "assets")
	siblingDir := filepath.Join(workDir, "docs", "shots")
	_ = os.MkdirAll(imgSub, 0o755)
	_ = os.MkdirAll(siblingDir, 0o755)
	_ = os.WriteFile(filepath.Join(imgSub, "截图 1.png"), pngBytes, 0o644)
	_ = os.WriteFile(filepath.Join(siblingDir, "after.png"), pngBytes, 0o644)

	for _, rel := range []string{"./assets/%E6%88%AA%E5%9B%BE%201.png", "截图 1.png", "../shots/after.png"} {
		rawImg, _ := json.Marshal(map[string]any{"path": rel, "baseDir": docDir, "thumb": true})
		resImg, err := svc.Call(ctx, "previewLocalImage", rawImg)
		if err != nil {
			t.Fatalf("previewLocalImage(%q) with baseDir failed: %v", rel, err)
		}
		if !strings.HasPrefix(resImg.(map[string]any)["dataUrl"].(string), "data:image/") {
			t.Fatalf("unexpected dataUrl for %q: %+v", rel, resImg)
		}
	}

	// 8. Standalone HTTP image proxy works even when taskId is empty (e.g. remote image inside a standalone .md doc)
	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer imgSrv.Close()
	sched.SetInlineImageHTTPClient(imgSrv.Client())
	defer sched.SetInlineImageHTTPClient(nil)
	rawRemote, _ := json.Marshal(map[string]any{"taskId": "", "url": imgSrv.URL + "/shot.png", "thumb": true})
	resRemote, err := svc.Call(ctx, "previewInlineImage", rawRemote)
	if err != nil {
		t.Fatalf("previewInlineImage with empty taskId failed: %v", err)
	}
	if !strings.HasPrefix(resRemote.(map[string]string)["dataUrl"], "data:image/") {
		t.Fatalf("unexpected standalone remote preview: %+v", resRemote)
	}
}
