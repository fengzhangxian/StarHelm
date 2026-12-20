package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func newWave37MockYunxiaoMCPServer(t *testing.T, onTool func(r *http.Request, toolName string, args map[string]any) string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess_yx_wave37")
		if method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"protocolVersion": "2025-03-26"},
			})
			return
		}
		if method == "tools/call" {
			params, _ := rpc["params"].(map[string]any)
			toolName, _ := params["name"].(string)
			args, _ := params["arguments"].(map[string]any)
			text := onTool(r, strings.TrimPrefix(toolName, "yunxiao__"), args)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": text}}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{}})
	}))
}

func TestWave37YunxiaoCurrentUserCacheInvalidation(t *testing.T) {
	var callsA, callsB atomic.Int32
	srvA := newWave37MockYunxiaoMCPServer(t, func(r *http.Request, toolName string, _ map[string]any) string {
		if toolName != "get_current_user" {
			return "{}"
		}
		callsA.Add(1)
		auth := r.Header.Get("X-Yunxiao-Token")
		if auth == "" {
			auth = r.Header.Get("Authorization")
		}
		if strings.Contains(auth, "token-2") {
			return `{"id":"u2","name":"Bob"}`
		}
		return `{"id":"u1","name":"Alice"}`
	})
	defer srvA.Close()

	srvB := newWave37MockYunxiaoMCPServer(t, func(_ *http.Request, toolName string, _ map[string]any) string {
		if toolName != "get_current_user" {
			return "{}"
		}
		callsB.Add(1)
		return `{"id":"u3","name":"Carol"}`
	})
	defer srvB.Close()

	y := &YunxiaoAdapter{}
	ctx := context.Background()

	cfg1 := domain.DefaultSettings()
	cfg1.YunxiaoEndpoint = srvA.URL
	cfg1.YunxiaoToken = "token-1"

	id, name := y.currentUser(ctx, cfg1)
	if id != "u1" || name != "Alice" || callsA.Load() != 1 {
		t.Fatalf("first fetch unexpected: id=%q name=%q callsA=%d", id, name, callsA.Load())
	}

	// Same endpoint + token hits cache.
	id, name = y.currentUser(ctx, cfg1)
	if id != "u1" || name != "Alice" || callsA.Load() != 1 {
		t.Fatalf("expected cache hit for same token, got id=%q name=%q callsA=%d", id, name, callsA.Load())
	}

	// Switching token invalidates immediately and fetches Bob.
	cfg2 := cfg1
	cfg2.YunxiaoToken = "token-2"
	id, name = y.currentUser(ctx, cfg2)
	if id != "u2" || name != "Bob" || callsA.Load() != 2 {
		t.Fatalf("expected refetch on token change, got id=%q name=%q callsA=%d", id, name, callsA.Load())
	}

	// Switching endpoint invalidates immediately and fetches Carol.
	cfg3 := cfg2
	cfg3.YunxiaoEndpoint = srvB.URL
	id, name = y.currentUser(ctx, cfg3)
	if id != "u3" || name != "Carol" || callsB.Load() != 1 {
		t.Fatalf("expected refetch on endpoint change, got id=%q name=%q callsB=%d", id, name, callsB.Load())
	}

	// Switching to a broken endpoint drops previous cached user rather than leaking Carol.
	badSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer badSrv.Close()
	cfgBad := cfg3
	cfgBad.YunxiaoEndpoint = badSrv.URL
	id, name = y.currentUser(ctx, cfgBad)
	if id != "" || name != "" {
		t.Fatalf("expected empty user on failed switched account, got id=%q name=%q", id, name)
	}
	if cid, cname := y.cachedCurrentUser(); cid != "" || cname != "" {
		t.Fatalf("expected stale cachedCurrentUser cleared on key switch, got id=%q name=%q", cid, cname)
	}
}

func TestWave37YunxiaoWorkflowStatusesCacheInvalidation(t *testing.T) {
	var callsA, callsB atomic.Int32
	handler := func(counter *atomic.Int32, epLabel string) func(r *http.Request, toolName string, args map[string]any) string {
		return func(r *http.Request, toolName string, args map[string]any) string {
			auth := r.Header.Get("X-Yunxiao-Token")
			if auth == "" {
				auth = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
			}
			switch toolName {
			case "search_projects":
				counter.Add(1)
				return `[{"id":"projA","name":"Alpha"},{"id":"projB","name":"Beta"}]`
			case "list_work_item_types":
				return `[{"id":"wt_1","defaultType":true}]`
			case "get_work_item_workflow":
				orgID, _ := args["organizationId"].(string)
				projID, _ := args["projectId"].(string)
				statusName := epLabel + "-" + auth + "-" + orgID + "-" + projID
				return `[{"id":"st_1","name":"` + statusName + `"}]`
			default:
				return "{}"
			}
		}
	}

	srvA := newWave37MockYunxiaoMCPServer(t, handler(&callsA, "epA"))
	defer srvA.Close()
	srvB := newWave37MockYunxiaoMCPServer(t, handler(&callsB, "epB"))
	defer srvB.Close()

	y := &YunxiaoAdapter{}
	ctx := context.Background()

	baseCfg := domain.DefaultSettings()
	baseCfg.YunxiaoEndpoint = srvA.URL
	baseCfg.YunxiaoToken = "tokA"
	baseCfg.YunxiaoOrgID = "org1"
	baseCfg.IncludedYXProjects = []string{" projB ", "projA", "projA"}

	st1 := y.FetchWorkflowStatuses(ctx, baseCfg, false)
	if len(st1) == 0 || st1[0].Name != "epA-tokA-org1-projA" || callsA.Load() != 1 {
		t.Fatalf("initial status fetch unexpected: st=%+v callsA=%d", st1, callsA.Load())
	}

	// Reordered / deduplicated IncludedYXProjects produces the same normalized cache key -> cache hit.
	sameKeyCfg := baseCfg
	sameKeyCfg.IncludedYXProjects = []string{"projA", "projB"}
	stSame := y.FetchWorkflowStatuses(ctx, sameKeyCfg, false)
	if len(stSame) == 0 || stSame[0].Name != "epA-tokA-org1-projA" || callsA.Load() != 1 {
		t.Fatalf("expected cache hit for equivalent IncludedYXProjects, got st=%+v callsA=%d", stSame, callsA.Load())
	}

	// Changing IncludedYXProjects invalidates cache immediately.
	projBCfg := baseCfg
	projBCfg.IncludedYXProjects = []string{"projB"}
	stProjB := y.FetchWorkflowStatuses(ctx, projBCfg, false)
	if len(stProjB) == 0 || stProjB[0].Name != "epA-tokA-org1-projB" || callsA.Load() != 2 {
		t.Fatalf("expected refetch on IncludedYXProjects change, got st=%+v callsA=%d", stProjB, callsA.Load())
	}

	// Changing OrgID invalidates cache immediately.
	org2Cfg := projBCfg
	org2Cfg.YunxiaoOrgID = "org2"
	stOrg2 := y.FetchWorkflowStatuses(ctx, org2Cfg, false)
	if len(stOrg2) == 0 || stOrg2[0].Name != "epA-tokA-org2-projB" || callsA.Load() != 3 {
		t.Fatalf("expected refetch on org change, got st=%+v callsA=%d", stOrg2, callsA.Load())
	}

	// Changing Token invalidates cache immediately.
	tokBCfg := org2Cfg
	tokBCfg.YunxiaoToken = "tokB"
	stTokB := y.FetchWorkflowStatuses(ctx, tokBCfg, false)
	if len(stTokB) == 0 || stTokB[0].Name != "epA-tokB-org2-projB" || callsA.Load() != 4 {
		t.Fatalf("expected refetch on token change, got st=%+v callsA=%d", stTokB, callsA.Load())
	}

	// Changing Endpoint invalidates cache immediately.
	epBCfg := tokBCfg
	epBCfg.YunxiaoEndpoint = srvB.URL
	stEpB := y.FetchWorkflowStatuses(ctx, epBCfg, false)
	if len(stEpB) == 0 || stEpB[0].Name != "epB-tokB-org2-projB" || callsB.Load() != 1 {
		t.Fatalf("expected refetch on endpoint change, got st=%+v callsB=%d", stEpB, callsB.Load())
	}
}

func TestWave37DidaCommentCacheInvalidationAndCredSwitch(t *testing.T) {
	var (
		mu              sync.Mutex
		commentCalls    = map[string]int{}
		failTokenB      bool
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess_dida_wave37_"+auth)
		if method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"protocolVersion": "2025-03-26"},
			})
			return
		}
		if method == "tools/call" {
			params, _ := rpc["params"].(map[string]any)
			toolName, _ := params["name"].(string)
			mu.Lock()
			var text string
			switch toolName {
			case "list_projects":
				text = `[{"id":"proj_1","name":"问题排查"}]`
			case "filter_tasks":
				text = `[{"id":"dt_shared_1","projectId":"proj_1","title":"钉钉任务","content":"来源：钉钉\ndingtalk:cid:msg1","status":0,"tags":["钉钉待办"],"modifiedTime":"2026-12-20T10:00:00.000+0800"}]`
			case "get_comment":
				commentCalls[auth]++
				if auth == "token-B" && failTokenB {
					mu.Unlock()
					http.Error(w, "temporary error", http.StatusInternalServerError)
					return
				}
				if auth == "token-B" {
					text = `[{"id":"cb1","title":"【进展】账号B最新进展","createdTime":"2026-12-20T10:05:00+0800"}]`
				} else {
					text = `[{"id":"ca1","title":"【进展】账号A私密进展","createdTime":"2026-12-20T10:00:00+0800"}]`
				}
			default:
				text = "{}"
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": text}}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{}})
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	adapter := &DidaAdapter{nowFn: func() time.Time { return now }}
	ctx := context.Background()

	cfgA := domain.DefaultSettings()
	cfgA.DidaEndpoint = srv.URL
	cfgA.DidaToken = "token-A"
	cfgA.DidaTimeRange = "all"

	// 1. Account A initial poll populates commentCache.
	resA1, err := adapter.FetchOpen(ctx, cfgA)
	if err != nil {
		t.Fatalf("account A poll 1 failed: %v", err)
	}
	if len(resA1.Tasks) != 1 || !strings.Contains(resA1.Tasks[0].LatestProgress, "账号A私密进展") {
		t.Fatalf("expected account A comment, got tasks=%+v", resA1.Tasks)
	}
	mu.Lock()
	cA1 := commentCalls["token-A"]
	mu.Unlock()
	if cA1 != 1 {
		t.Fatalf("expected 1 get_comment call for token-A, got %d", cA1)
	}

	// 2. Account A second poll reuses commentCache (no extra get_comment call).
	now = now.Add(15 * time.Second)
	if _, err := adapter.FetchOpen(ctx, cfgA); err != nil {
		t.Fatalf("account A poll 2 failed: %v", err)
	}
	mu.Lock()
	cA2 := commentCalls["token-A"]
	mu.Unlock()
	if cA2 != 1 {
		t.Fatalf("expected cached comment reuse for token-A, got %d calls", cA2)
	}

	// 3. InvalidateCache clears commentCache so next poll refetches immediately.
	adapter.InvalidateCache()
	adapter.mu.Lock()
	cacheNil := adapter.commentCache == nil && adapter.commentCacheKey == ""
	adapter.mu.Unlock()
	if !cacheNil {
		t.Fatalf("expected InvalidateCache to clear commentCache and commentCacheKey")
	}
	if _, err := adapter.FetchOpen(ctx, cfgA); err != nil {
		t.Fatalf("account A poll after InvalidateCache failed: %v", err)
	}
	mu.Lock()
	cA3 := commentCalls["token-A"]
	mu.Unlock()
	if cA3 != 2 {
		t.Fatalf("expected refetch after InvalidateCache, got %d calls", cA3)
	}

	// 4. Switching to Account B while get_comment fails must NOT leak Account A's cached comment.
	cfgB := cfgA
	cfgB.DidaToken = "token-B"
	mu.Lock()
	failTokenB = true
	mu.Unlock()
	resBFail, err := adapter.FetchOpen(ctx, cfgB)
	if err != nil {
		t.Fatalf("account B poll (with failing get_comment) failed: %v", err)
	}
	if len(resBFail.Tasks) != 1 {
		t.Fatalf("expected 1 task for account B, got %d", len(resBFail.Tasks))
	}
	if strings.Contains(resBFail.Tasks[0].LatestProgress, "账号A私密进展") {
		t.Fatalf("cross-account comment leak detected! got %q", resBFail.Tasks[0].LatestProgress)
	}

	// 5. Account B poll succeeds and caches Account B's own comment.
	mu.Lock()
	failTokenB = false
	mu.Unlock()
	resBOK, err := adapter.FetchOpen(ctx, cfgB)
	if err != nil {
		t.Fatalf("account B poll failed: %v", err)
	}
	if len(resBOK.Tasks) != 1 || !strings.Contains(resBOK.Tasks[0].LatestProgress, "账号B最新进展") {
		t.Fatalf("expected account B comment, got %+v", resBOK.Tasks)
	}
}

func TestWave37ValidateDWSDownloadURLRejectsLoopbackByDefault(t *testing.T) {
	// Default production dwsReleaseAPIs must reject all loopback targets (SSRF protection).
	rejected := []string{
		"http://127.0.0.1:8080/x.zip",
		"https://127.0.0.1:8443/x.zip",
		"http://localhost:8080/x.zip",
		"http://[::1]:8080/x.zip",
		"http://github.com/org/repo/releases/download/v1/dws.zip",
		"https://evil.example.com/dws.zip",
	}
	for _, u := range rejected {
		if err := validateDWSDownloadURL(u); err == nil {
			t.Fatalf("expected validateDWSDownloadURL(%q) to be rejected under default dwsReleaseAPIs", u)
		}
	}

	// Official HTTPS hosts remain allowed.
	for _, u := range []string{
		"https://gitee.com/DingTalk-Real-AI/dingtalk-workspace-cli/releases/download/v1.0.0/dws.zip",
		"https://github.com/DingTalk-Real-AI/dingtalk-workspace-cli/releases/download/v1.0.0/dws.zip",
		"https://objects.githubusercontent.com/github-production-release-asset/dws.zip",
	} {
		if err := validateDWSDownloadURL(u); err != nil {
			t.Fatalf("expected official URL %q to be allowed, got: %v", u, err)
		}
	}

	// When dwsReleaseAPIs explicitly points to loopback (unit tests), loopback http/https is permitted.
	origAPIs := dwsReleaseAPIs
	t.Cleanup(func() { dwsReleaseAPIs = origAPIs })
	dwsReleaseAPIs = []struct {
		name string
		url  string
	}{{name: "Loopback Test", url: "http://127.0.0.1:18080/latest"}}

	for _, u := range []string{
		"http://127.0.0.1:8080/x.zip",
		"http://localhost:8080/x.zip",
		"http://[::1]:8080/x.zip",
	} {
		if err := validateDWSDownloadURL(u); err != nil {
			t.Fatalf("expected loopback URL %q to be allowed when dwsReleaseAPIs is loopback, got: %v", u, err)
		}
	}
	if err := validateDWSDownloadURL("file://localhost/x.zip"); err == nil {
		t.Fatalf("expected non-http(s) loopback URL to stay rejected even in loopback test mode")
	}
}

func TestWave37WriteDWSBinaryAtomicallyPreservesTargetOnFailure(t *testing.T) {
	t.Run("direct replacement leaves no bak", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "dws.exe")
		if err := os.WriteFile(target, []byte("OLD_BIN"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeDWSBinaryAtomically(bytes.NewReader([]byte("NEW_BIN")), target, "dws.exe"); err != nil {
			t.Fatalf("writeDWSBinaryAtomically failed: %v", err)
		}
		got, err := os.ReadFile(target)
		if err != nil || string(got) != "NEW_BIN" {
			t.Fatalf("expected NEW_BIN, got err=%v content=%q", err, string(got))
		}
		if _, err := os.Stat(target + ".bak"); !os.IsNotExist(err) {
			t.Fatalf("expected no .bak left behind, stat err=%v", err)
		}
	})

	t.Run("fallback bak swap succeeds and cleans up bak", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "dws.exe")
		if err := os.WriteFile(target, []byte("OLD_BIN"), 0o755); err != nil {
			t.Fatal(err)
		}

		origRename := dwsRenameFile
		t.Cleanup(func() { dwsRenameFile = origRename })
		firstAttempt := true
		dwsRenameFile = func(oldpath, newpath string) error {
			if firstAttempt && newpath == target {
				firstAttempt = false
				return errors.New("simulated direct replace conflict")
			}
			return os.Rename(oldpath, newpath)
		}

		if err := writeDWSBinaryAtomically(bytes.NewReader([]byte("NEW_BIN_SWAP")), target, "dws.exe"); err != nil {
			t.Fatalf("expected fallback bak swap to succeed, got: %v", err)
		}
		got, err := os.ReadFile(target)
		if err != nil || string(got) != "NEW_BIN_SWAP" {
			t.Fatalf("expected NEW_BIN_SWAP, got err=%v content=%q", err, string(got))
		}
		if _, err := os.Stat(target + ".bak"); !os.IsNotExist(err) {
			t.Fatalf("expected .bak removed on success, stat err=%v", err)
		}
	})

	t.Run("retry failure restores original targetExe", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "dws.exe")
		if err := os.WriteFile(target, []byte("ORIGINAL_HEALTHY_BIN"), 0o755); err != nil {
			t.Fatal(err)
		}

		origRename := dwsRenameFile
		t.Cleanup(func() { dwsRenameFile = origRename })
		bakPath := target + ".bak"
		dwsRenameFile = func(oldpath, newpath string) error {
			// Fail both tmp->target attempts, allow target->bak and bak->target rollback.
			if newpath == target && oldpath != bakPath {
				return errors.New("simulated rename failure")
			}
			return os.Rename(oldpath, newpath)
		}

		err := writeDWSBinaryAtomically(bytes.NewReader([]byte("BROKEN_NEW_BIN")), target, "dws.exe")
		if err == nil {
			t.Fatalf("expected writeDWSBinaryAtomically to return error on rename failure")
		}
		got, readErr := os.ReadFile(target)
		if readErr != nil || string(got) != "ORIGINAL_HEALTHY_BIN" {
			t.Fatalf("expected original target preserved after failure, got err=%v content=%q", readErr, string(got))
		}
		if _, statErr := os.Stat(bakPath); !os.IsNotExist(statErr) {
			t.Fatalf("expected .bak restored back to target, stat err=%v", statErr)
		}
	})

	t.Run("bak rename failure preserves original targetExe", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "dws.exe")
		if err := os.WriteFile(target, []byte("STILL_INTACT_BIN"), 0o755); err != nil {
			t.Fatal(err)
		}

		origRename := dwsRenameFile
		t.Cleanup(func() { dwsRenameFile = origRename })
		dwsRenameFile = func(_, _ string) error {
			return errors.New("file locked by OS")
		}

		if err := writeDWSBinaryAtomically(bytes.NewReader([]byte("NEW_BIN")), target, "dws.exe"); err == nil {
			t.Fatalf("expected error when both direct and backup renames fail")
		}
		got, readErr := os.ReadFile(target)
		if readErr != nil || string(got) != "STILL_INTACT_BIN" {
			t.Fatalf("expected original target untouched, got err=%v content=%q", readErr, string(got))
		}
	})
}

func TestWave37InstallDWSRejectsOversizedArchive(t *testing.T) {
	wantAsset := dwsReleaseAssetCandidates(runtime.GOOS, runtime.GOARCH)[0]

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v9.9.9",
				"assets": []map[string]any{
					{"name": wantAsset, "browser_download_url": srv.URL + "/" + wantAsset},
				},
			})
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(bytes.Repeat([]byte("A"), 128))
	}))
	defer srv.Close()

	origAPIs := dwsReleaseAPIs
	origMax := maxDWSArchiveBytes
	t.Cleanup(func() {
		dwsReleaseAPIs = origAPIs
		maxDWSArchiveBytes = origMax
	})
	dwsReleaseAPIs = []struct {
		name string
		url  string
	}{{name: "Oversize Mock", url: srv.URL + "/latest"}}
	maxDWSArchiveBytes = 64

	root := t.TempDir()
	_, err := InstallDWS(context.Background(), root)
	if err == nil {
		t.Fatalf("expected InstallDWS to reject archive larger than maxDWSArchiveBytes")
	}
	if !strings.Contains(err.Error(), "超出安全上限") {
		t.Fatalf("expected explicit size-limit error, got: %v", err)
	}
	target := ManagedDWSPath(root)
	if _, statErr := os.Stat(target); !os.IsNotExist(statErr) {
		t.Fatalf("expected target binary not created on oversized archive, stat err=%v", statErr)
	}
	entries, _ := os.ReadDir(filepath.Dir(target))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "dws-") {
			t.Fatalf("expected temp download archive cleaned up, found lingering file: %s", e.Name())
		}
	}
}
