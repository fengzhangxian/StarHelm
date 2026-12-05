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

func TestReleaseCenterRealBrowser(t *testing.T) {
	driverPath := strings.TrimSpace(os.Getenv("STARHELM_REL_E2E_DRIVER"))
	if driverPath == "" {
		t.Skip("STARHELM_REL_E2E_DRIVER not set")
	}
	if _, err := os.Stat(driverPath); err != nil {
		t.Skipf("Release E2E driver not found at %s", driverPath)
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not on PATH")
	}

	ctx := context.Background()
	repoDir := t.TempDir()
	wbRunGit(t, repoDir, "init", "-b", "release/prod-e2e")
	wbRunGit(t, repoDir, "config", "user.email", "e2e@starhelm.local")
	wbRunGit(t, repoDir, "config", "user.name", "StarHelm E2E")
	_ = os.WriteFile(filepath.Join(repoDir, "application-prod.yml"), []byte("order.timeout=30s\n"), 0o644)
	_ = os.WriteFile(filepath.Join(repoDir, "order.go"), []byte("package main\n"), 0o644)
	wbRunGit(t, repoDir, "add", ".")
	wbRunGit(t, repoDir, "commit", "-m", "seed repo")

	dataDir := t.TempDir()
	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg, _ := st.LoadSettings(ctx)
	cfg.OnboardingCompleted = true
	cfg.RoleProfile = "dev"
	_ = st.SaveSettings(ctx, cfg)

	now := time.Now().UTC()
	earlier := now.Add(-30 * time.Minute)

	// 1. Already staged older pending_prod task sharing order.go & order.timeout
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "t_existing_overlap",
		ExternalID:  "ext_existing_overlap",
		Source:      domain.SourceLocal,
		SourceLabel: "本地任务",
		Title:       "旧版订单超时设置 15s",
		Status:      domain.StatusDone,
		IsCodeTask:  true,
		RepoPath:    repoDir,
		BranchName:  "release/prod-e2e",
		Summary:     "已发布测试环境，Apollo 配置 order.timeout=15s",
		Files:       []domain.FileChange{{Path: "order.go"}, {Path: "application-prod.yml"}},
		Release: &domain.ReleaseRecord{
			Stage:     domain.ReleaseStagePendingProd,
			Batch:     "v1.2.0",
			Repos:     []domain.ReleaseRepoEntry{{Name: filepath.Base(repoDir), Dir: repoDir, Branch: "release/prod-e2e", Files: []string{"order.go", "application-prod.yml"}}},
			Files:     []string{"order.go", "application-prod.yml"},
			Configs:   []string{"order.timeout=15s"},
			StagedAt:  &earlier,
			UpdatedAt: earlier,
		},
		CompletedAt: &earlier,
		CreatedAt:   earlier,
		UpdatedAt:   earlier,
	})

	// 2. Review task (test passed, waiting for production window) overlapping order.go & order.timeout
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "t_rev_stage",
		ExternalID:  "ext_rev_stage",
		Source:      domain.SourceLocal,
		SourceLabel: "本地任务",
		Title:       "订单超时调大到 30s",
		Status:      domain.StatusReview,
		IsCodeTask:  true,
		RepoPath:    repoDir,
		BranchName:  "release/prod-e2e",
		Summary:     "已完成测试环境验证，Apollo 配置调整为 order.timeout=30s，等待周五发版窗口上线。",
		Files:       []domain.FileChange{{Path: "order.go"}, {Path: "application-prod.yml"}},
		CreatedAt:   now,
		UpdatedAt:   now,
	})

	// 3. Review task (direct-to-prod hotfix already deployed in same session)
	_ = st.SaveTask(ctx, domain.Task{
		ID:          "t_rev_direct",
		ExternalID:  "ext_rev_direct",
		Source:      domain.SourceLocal,
		SourceLabel: "本地任务",
		Title:       "紧急修复支付回调签名",
		Status:      domain.StatusReview,
		IsCodeTask:  true,
		RepoPath:    repoDir,
		BranchName:  "hotfix/pay-sign",
		Summary:     "已定位并修复签名校验逻辑，已发布到生产环境并线上验证生效。",
		Files:       []domain.FileChange{{Path: "pay.go"}},
		CreatedAt:   now,
		UpdatedAt:   now,
	})

	var sseMu sync.Mutex
	sseClients := map[chan string]struct{}{}
	emit := func(event string, payload any) {
		b, _ := json.Marshal(map[string]any{"event": event, "payload": payload})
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

	prober := probe.New()
	syncer := sources.NewSyncer(st)
	reg := agents.NewRegistry()
	sched := scheduler.New(st, prober, syncer, reg, nil, emit)
	svc := NewService(st, sched, nil, nil, true)

	uiDir, err := filepath.Abs(filepath.Join("..", "..", "ui"))
	if err != nil {
		t.Fatal(err)
	}
	rawIndex, err := os.ReadFile(filepath.Join(uiDir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	bridgeScript := `<script>
window.starhelmCall = async function(action, payload) {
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
		ch := make(chan string, 256)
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
	t.Logf("Release Center E2E output:\n%s", string(out))
	if err != nil {
		t.Fatalf("Release Center Real Browser E2E failed: %v", err)
	}
}

func TestReleaseCenterStressAndVisualAudit(t *testing.T) {
	driverPath := strings.TrimSpace(os.Getenv("STARHELM_REL_STRESS_DRIVER"))
	if driverPath == "" {
		t.Skip("STARHELM_REL_STRESS_DRIVER not set")
	}
	if _, err := os.Stat(driverPath); err != nil {
		t.Skipf("Stress audit driver not found at %s", driverPath)
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not on PATH")
	}

	ctx := context.Background()
	parentDir := t.TempDir()
	repos := []string{"svc-order", "svc-pay", "web-admin"}
	repoDirs := make([]string, len(repos))
	repoShas := make([]string, len(repos))
	for i, name := range repos {
		d := filepath.Join(parentDir, name)
		_ = os.MkdirAll(d, 0o755)
		wbRunGit(t, d, "init", "-b", "release/20261205")
		wbRunGit(t, d, "config", "user.email", "e2e@starhelm.local")
		wbRunGit(t, d, "config", "user.name", "StarHelm Audit")
		_ = os.WriteFile(filepath.Join(d, "main.go"), []byte("package main\n// v1\n"), 0o644)
		wbRunGit(t, d, "add", ".")
		wbRunGit(t, d, "commit", "-m", "v1")
		repoShas[i] = strings.TrimSpace(wbRunGit(t, d, "rev-parse", "--short=8", "HEAD"))
		// Land a 2nd commit on svc-order so stale commit detection triggers!
		if i == 0 {
			_ = os.WriteFile(filepath.Join(d, "main.go"), []byte("package main\n// v2\n"), 0o644)
			wbRunGit(t, d, "add", ".")
			wbRunGit(t, d, "commit", "-m", "v2")
		}
		repoDirs[i] = d
	}

	dataDir := t.TempDir()
	st, err := store.Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cfg, _ := st.LoadSettings(ctx)
	cfg.OnboardingCompleted = true
	cfg.RoleProfile = "dev"
	_ = st.SaveSettings(ctx, cfg)

	now := time.Now().UTC()
	// Seed 50 pending_prod tasks (sharing 3 real repos, overlaps, blocked items, empty commit + MR URL on pend_0)
	for i := 0; i < 50; i++ {
		ri := i % len(repos)
		ts := now.Add(-time.Duration(50-i) * time.Minute)
		commit := repoShas[ri]
		mrURL := ""
		if i == 0 {
			commit = "" // specifically tests empty-commit + MR URL serialization!
			mrURL = "https://codeup.example.com/mr/101"
		}
		blocked := i >= 45
		batch := "v1.8.0"
		if i%3 == 1 {
			batch = "v1.9.0"
		}
		fileName := fmt.Sprintf("handler_%d.go", i%10)
		cfgLine := fmt.Sprintf("order.timeout=%ds", 15+(i%5)*5)
		_ = st.SaveTask(ctx, domain.Task{
			ID:          fmt.Sprintf("pend_%d", i),
			ExternalID:  fmt.Sprintf("ext_pend_%d", i),
			Source:      domain.SourceYunxiao,
			SourceLabel: "云效 · WTFP-1485",
			SourceURL:   "https://devops.aliyun.com/projex/project/demo/workitem/1485",
			Title:       fmt.Sprintf("[%s] 需求交付项 #%02d", repos[ri], i+1),
			Description: fmt.Sprintf("原始需求背景：为 %s 补充批量操作能力并同步调整配置 %s。", repos[ri], cfgLine),
			Status:      domain.StatusDone,
			IsCodeTask:  true,
			RepoPath:    repoDirs[ri],
			BranchName:  "release/20261205",
			Summary:     fmt.Sprintf("已完成测试环境验证，涉及 %s 配置 %s。", repos[ri], cfgLine),
			Files:       []domain.FileChange{{Path: fileName}},
			Release: &domain.ReleaseRecord{
				Stage:         domain.ReleaseStagePendingProd,
				Blocked:       blocked,
				BlockedReason: map[bool]string{true: "测试重新打开返工中"}[blocked],
				Batch:         batch,
				Repos: []domain.ReleaseRepoEntry{{
					Name:   repos[ri],
					Dir:    repoDirs[ri],
					Branch: "release/20261205",
					Commit: commit,
					MRURL:  mrURL,
					Files:  []string{fileName},
				}},
				Files:      []string{fileName},
				Configs:    []string{cfgLine},
				Migrations: []string{fmt.Sprintf("migrations/00%d_idx.sql", (i%4)+1)},
				CustomChanges: func() []domain.ReleaseCustomChange {
					if i%5 == 0 {
						return []domain.ReleaseCustomChange{
							{Category: "Kafka", Detail: "新增 Topic oona.material.events（6 分区）"},
							{Category: "Elasticsearch", Detail: "索引 oona_materials_v2 新增 batch_tag 字段"},
						}
					}
					return nil
				}(),
				VerifyPoints: []string{"核心下单与回调冒烟验证"},
				StagedAt:     &ts,
				UpdatedAt:    ts,
			},
			CompletedAt: &ts,
			CreatedAt:   ts,
			UpdatedAt:   ts,
		})
	}
	// Seed 30 released_prod tasks (10 direct-prod + 20 batched)
	for i := 0; i < 30; i++ {
		ts := now.Add(-time.Duration(100+i) * time.Minute)
		_ = st.SaveTask(ctx, domain.Task{
			ID:          fmt.Sprintf("rel_done_%d", i),
			ExternalID:  fmt.Sprintf("ext_rel_done_%d", i),
			Source:      domain.SourceLocal,
			SourceLabel: "本地任务",
			Title:       fmt.Sprintf("历史已发生产项 #%02d", i+1),
			Status:      domain.StatusDone,
			IsCodeTask:  true,
			Release: &domain.ReleaseRecord{
				Stage:      domain.ReleaseStageReleasedProd,
				DirectProd: i < 10,
				Batch:      "v1.7.0",
				StagedAt:   &ts,
				ReleasedAt: &ts,
				UpdatedAt:  ts,
			},
			CompletedAt: &ts,
			CreatedAt:   ts,
			UpdatedAt:   ts,
		})
	}
	// Seed 1 read-only verify task & 1 deploy task in review status
	_ = st.SaveTask(ctx, domain.Task{
		ID: "t_verify_rev", ExternalID: "ext_verify_rev", Source: domain.SourceLocal, SourceLabel: "发版任务",
		Title: "发版前核对：v1.8.0（2项）", Status: domain.StatusReview, IsCodeTask: true, RepoPath: repoDirs[0],
		StationID: domain.StationOrca, StationName: "Orca",
		LiveScreen: "> 检查发版清单\n核对通过，无冲突。\n",
		Summary:    "已完成只读发版核对，无冲突。",
		Release:    &domain.ReleaseRecord{DeployMode: "verify", SourceTaskIDs: []string{"pend_0", "pend_1"}, Batch: "v1.8.0", UpdatedAt: now},
		CreatedAt:  now, UpdatedAt: now,
	})
	_ = st.SaveTask(ctx, domain.Task{
		ID: "t_deploy_rev", ExternalID: "ext_deploy_rev", Source: domain.SourceLocal, SourceLabel: "发版任务",
		Title: "生产发布：v1.8.0（2项）", Status: domain.StatusReview, IsCodeTask: true, RepoPath: repoDirs[0],
		Summary: "已完成部分生产发布，pend_0 已上线，pend_1 延期。",
		Release: &domain.ReleaseRecord{DeployMode: "deploy", SourceTaskIDs: []string{"pend_0", "pend_1"}, Batch: "v1.8.0", UpdatedAt: now},
		CreatedAt: now, UpdatedAt: now,
	})

	var sseMu sync.Mutex
	sseClients := map[chan string]struct{}{}
	emit := func(event string, payload any) {
		b, _ := json.Marshal(map[string]any{"event": event, "payload": payload})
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

	sched := scheduler.New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, emit)
	svc := NewService(st, sched, nil, nil, true)

	uiDir, _ := filepath.Abs(filepath.Join("..", "..", "ui"))
	rawIndex, err := os.ReadFile(filepath.Join(uiDir, "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	bridgeScript := `<script>
window.starhelmCall = async function(action, payload) {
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
	mux.HandleFunc("/e2e/emit-sse", func(w http.ResponseWriter, r *http.Request) {
		emit("state:changed", nil)
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/events", func(w http.ResponseWriter, r *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flusher", 500)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		ch := make(chan string, 256)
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

	srv := httptest.NewServer(mux)
	defer srv.Close()

	runCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "node", driverPath)
	cmd.Env = append(os.Environ(),
		"STARHELM_E2E_URL="+srv.URL,
		"STARHELM_E2E_DIR="+t.TempDir(),
		"STARHELM_SHOT_DIR="+strings.TrimSpace(os.Getenv("STARHELM_SHOT_DIR")),
	)
	out, err := cmd.CombinedOutput()
	t.Logf("Release Center Stress & Audit output:\n%s", string(out))
	if err != nil {
		t.Fatalf("Release Center Stress & Visual Audit failed: %v", err)
	}
}
