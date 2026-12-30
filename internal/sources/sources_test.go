package sources

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/store"
)

type fakeAdapter struct {
	id         string
	name       string
	items      []domain.Task
	fetchErr   error
	wbErr      error
	wbCount    int
	lastWBNote string
}

func (f *fakeAdapter) ID() string   { return f.id }
func (f *fakeAdapter) Name() string { return f.name }
func (f *fakeAdapter) FetchOpen(context.Context, domain.AppSettings) (FetchResult, error) {
	if f.fetchErr != nil {
		return FetchResult{}, f.fetchErr
	}
	projs := map[string]bool{}
	for _, it := range f.items {
		if it.SourceProjectID != "" {
			projs[it.SourceProjectID] = true
		}
	}
	return FetchResult{Tasks: f.items, FetchedProjects: projs, Complete: true}, nil
}
func (f *fakeAdapter) Writeback(_ context.Context, _ domain.AppSettings, _ domain.Task, note string) (string, error) {
	if f.wbErr != nil {
		return "", f.wbErr
	}
	f.wbCount++
	f.lastWBNote = note
	return "", nil
}
func (f *fakeAdapter) CreateRemoteTask(_ context.Context, _ domain.AppSettings, t domain.Task) (domain.Task, error) {
	t.ExternalID = "remote-created-1"
	return t, nil
}
func (f *fakeAdapter) UpdateRemoteTask(_ context.Context, _ domain.AppSettings, _ domain.Task) error {
	return nil
}

func TestDingTalkParserAndCompletionNote(t *testing.T) {
	content := "出处：测试群 @我\n要做：排查导出 504 超时\n验收：5000 条导出在 5 秒内完成\n锚点：conv_987654\n【进展】11-28 09:00 已定位慢查询"
	parsed := ParseDingTalkFromDida("问题排查", "排查导出 504", content, []string{"钉钉"}, nil)
	if !parsed.IsDingTalk || parsed.Anchor != "conv_987654" || parsed.Category != "问题排查" {
		t.Fatalf("unexpected parse: %+v", parsed)
	}
	if len(parsed.Fields) < 3 || !strings.Contains(parsed.LatestProgress, "已定位慢查询") {
		t.Fatalf("missing structured fields or progress: %+v", parsed)
	}
	note := FormatDidaCompletionNote(time.Date(2026, 11, 28, 14, 5, 0, 0, time.Local), "优化导出流式查询，单测全过")
	if !strings.HasPrefix(note, "【完成】11-28 14:05 依据：") {
		t.Fatalf("unexpected completion format: %s", note)
	}

	// Yunxiao rich-text {"htmlValue":"..."} unwrapping & HTML -> Markdown conversion
	rich := `{"htmlValue":" <article class=\"4ever-article\"> <p style=\"text-align:left;\">修复角色权限校验&amp;日志</p> <p>补充单测</p> </article>"}`
	cleaned := cleanRichDescription(rich)
	if strings.Contains(cleaned, "htmlValue") || strings.Contains(cleaned, "<p") || !strings.Contains(cleaned, "修复角色权限校验&日志") || !strings.Contains(cleaned, "补充单测") {
		t.Fatalf("unexpected cleaned rich description: %q", cleaned)
	}

	// Full Yunxiao HTML with headings, bold, inline code, ordered + nested unordered lists
	richFull := `{"htmlValue":"<article class=\"4ever-article\"><h3>问题背景</h3><p>线上进详情的 <code>detail_open</code> 走了攒批延迟。</p><h3>需要做什么（App 端）</h3><ol><li><p><strong>进详情立刻发 <code>detail_open</code></strong>：立即上报。</p></li><li><p><strong>想要和收藏接口带上推荐来源</strong>：调用 <code>POST /api/v1/want</code>：</p><ul><li><p>推荐入口：传 <code>source=\"recommendation\"</code>。</p></li><li><p>非推荐入口：传真实来源。</p></li></ul></li></ol><h3>目标</h3><ul><li><p>准确归因到推荐曝光。</p></li></ul></article>"}`
	mdFull := cleanRichDescription(richFull)
	for _, want := range []string{
		"### 问题背景",
		"`detail_open`",
		"### 需要做什么（App 端）",
		"1. **进详情立刻发 `detail_open`**：立即上报。",
		"2. **想要和收藏接口带上推荐来源**：调用 `POST /api/v1/want`：",
		"  - 推荐入口：传 `source=\"recommendation\"`。",
		"  - 非推荐入口：传真实来源。",
		"### 目标",
		"- 准确归因到推荐曝光。",
	} {
		if !strings.Contains(mdFull, want) {
			t.Fatalf("cleanRichDescription missing Markdown %q in:\n%s", want, mdFull)
		}
	}
	// Pure plain-to-Markdown upgrade must NOT trigger a noisy "远端描述已修改" diff banner
	legacyPlain := "问题背景\n线上进详情的 detail_open 走了攒批延迟。\n需要做什么（App 端）\n进详情立刻发 detail_open：立即上报。\n想要和收藏接口带上推荐来源：调用 POST /api/v1/want：\n推荐入口：传 source=\"recommendation\"。\n非推荐入口：传真实来源。\n目标\n准确归因到推荐曝光。"
	if !isPureFormattingChange(legacyPlain, mdFull) {
		t.Fatalf("expected legacy plain -> markdown upgrade to be treated as pure formatting change")
	}
	if isPureFormattingChange(legacyPlain, mdFull+"\n- 新增验收项") {
		t.Fatalf("expected real text addition NOT to be treated as pure formatting change")
	}
}

func TestSyncerDedupSourceUpdatesAndWritebackIdempotency(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()

	dida := &fakeAdapter{
		id:   "dida365",
		name: "滴答清单",
		items: []domain.Task{
			{Source: domain.SourceDingTalkDida, ExternalID: "ext-1", SourceProjectID: "p1", Title: "排查 504", LatestProgress: "【进展】v1"},
			{Source: domain.SourceDida, ExternalID: "ext-2", SourceProjectID: "p1", Title: "待自动归档任务"},
		},
	}
	broken := &fakeAdapter{id: "yunxiao", name: "云效", fetchErr: errors.New("network timeout")}

	syncer := NewSyncer(st, dida, broken)
	cfg := domain.DefaultSettings()

	// Sync 3 times -> idempotent (A1/A3), broken source doesn't block healthy source (§4.2)
	for i := 0; i < 3; i++ {
		sts := syncer.SyncAll(ctx, cfg)
		if !sts[0].Ready || sts[1].Ready {
			t.Fatalf("expected dida ready and yunxiao degraded: %+v", sts)
		}
	}
	all, _ := st.ListTasks(ctx)
	if len(all) != 2 {
		t.Fatalf("expected 2 deduplicated tasks, got %d", len(all))
	}

	// Mark ext-1 as running; update its progress at source -> must flag SourceChanged without resetting status (§4.2)
	t1, _ := st.FindByExternalID(ctx, domain.SourceDingTalkDida, "ext-1")
	t1.Status = domain.StatusRunning
	_ = st.SaveTask(ctx, *t1)

	dida.items = []domain.Task{
		{Source: domain.SourceDingTalkDida, ExternalID: "ext-1", SourceProjectID: "p1", Title: "排查 504", LatestProgress: "【进展】v2 新线索"},
		// ext-2 removed at source -> inbox card must auto-archive (§4.2)
	}
	syncer.SyncAll(ctx, cfg)

	t1After, _ := st.GetTask(ctx, t1.ID)
	if t1After.Status != domain.StatusRunning || !t1After.SourceChanged || !strings.Contains(t1After.SourceUpdateMsg, "v2 新线索") {
		t.Fatalf("running card update rule violated: %+v", t1After)
	}
	t2After, _ := st.FindByExternalID(ctx, domain.SourceDida, "ext-2")
	if t2After.Status != domain.StatusArchived {
		t.Fatalf("expected inbox task closed at source to auto-archive, got %s", t2After.Status)
	}

	// Writeback failure -> retry -> idempotency (F4)
	dida.wbErr = errors.New("offline")
	if _, err := syncer.Writeback(ctx, cfg, *t1After, "验证通过"); err == nil {
		t.Fatalf("expected error while offline")
	}
	dida.wbErr = nil
	if _, err := syncer.Writeback(ctx, cfg, *t1After, "验证通过"); err != nil {
		t.Fatalf("expected writeback retry to succeed: %v", err)
	}
	if _, err := syncer.Writeback(ctx, cfg, *t1After, "验证通过"); err != nil {
		t.Fatalf("expected idempotent repeat writeback to succeed: %v", err)
	}
	if dida.wbCount != 1 {
		t.Fatalf("expected exactly 1 upstream writeback call, got %d", dida.wbCount)
	}
}

func TestDidaOAuthPKCEAndCustomHeaders(t *testing.T) {
	// 1. Custom headers parser (JSON + Key: Value lines)
	h1 := ParseCustomHeaders(`{"X-Test":"123","X-Mode":"local"}`)
	if h1["X-Test"] != "123" || h1["X-Mode"] != "local" {
		t.Fatalf("unexpected JSON headers: %+v", h1)
	}
	h2 := ParseCustomHeaders("X-Api-Key: abc\n# comment\nX-Org: win")
	if h2["X-Api-Key"] != "abc" || h2["X-Org"] != "win" {
		t.Fatalf("unexpected line headers: %+v", h2)
	}

	// 2. End-to-end RFC 8414 + RFC 7591 + PKCE S256 OAuth flow against local mock server
	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"authorization_endpoint": srv.URL + "/oauth/authorize",
			"token_endpoint":         srv.URL + "/oauth/token",
			"registration_endpoint":  srv.URL + "/oauth/register",
		})
	})
	mux.HandleFunc("/oauth/register", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "dyn-client-1"})
	})
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.FormValue("code") != "auth-code-xyz" || r.FormValue("code_verifier") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "tok-live-999",
			"refresh_token": "ref-live-888",
			"expires_in":    3600,
		})
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	res, err := AuthorizeDidaOAuth(context.Background(), srv.URL, func(authURL string) error {
		u, err := url.Parse(authURL)
		if err != nil {
			return err
		}
		q := u.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("client_id") != "dyn-client-1" {
			t.Errorf("missing PKCE/client params in %s", authURL)
		}
		cb := q.Get("redirect_uri") + "?code=auth-code-xyz&state=" + url.QueryEscape(q.Get("state"))
		go func() {
			resp, err := http.Get(cb)
			if err == nil && resp != nil {
				_ = resp.Body.Close()
			}
		}()
		return nil
	})
	if err != nil {
		t.Fatalf("AuthorizeDidaOAuth: %v", err)
	}
	if res.AccessToken != "tok-live-999" || res.RefreshToken != "ref-live-888" || res.ExpiresAt == "" {
		t.Fatalf("unexpected OAuthResult: %+v", res)
	}

	// 3. Multi-object concatenated NDJSON decoding (actual mcp.dida365.com response shape!)
	ndjson := "{\"id\":\"p1\",\"name\":\"任务\"}\n{\"id\":\"p2\",\"name\":\"问题排查\"}\n{\"id\":\"inbox\",\"name\":\"Inbox\"}"
	objs := decodeJSONObjects(ndjson, "projects")
	if len(objs) != 3 || strAny(objs[1]["name"]) != "问题排查" {
		t.Fatalf("expected 3 decoded NDJSON objects, got %d: %+v", len(objs), objs)
	}
}

func TestDidaOAuthHooksFallbackCancelAndDWSURLExtract(t *testing.T) {
	// 1. Real dws auth login output URL extraction
	dwsLine := "  https://login.dingtalk.com/oauth2/auth?caller=dws&client_id=dingmbw5n9ktkkbbjv3g&redirect_uri=http%3A%2F%2F127.0.0.1%3A4055%2Fcallback&response_type=code&scope=openid+corpid"
	gotURL := extractFirstHTTPURL(dwsLine)
	if gotURL != strings.TrimSpace(dwsLine) {
		t.Fatalf("extractFirstHTTPURL mismatch:\n got: %q\nwant: %q", gotURL, strings.TrimSpace(dwsLine))
	}
	if extractFirstHTTPURL("Please complete QR code authorization in the browser.") != "" {
		t.Fatalf("expected empty URL for plain text line")
	}

	// 1b. dws auth status JSON parses user_name & user_id and merges into EffectiveDingTalkSelfAliases
	rawStatus := []byte(`{"authenticated":true,"token_valid":true,"refresh_token_valid":true,"corp_name":"测试科技","user_name":"冯彰显","user_id":"u_123"}`)
	st, ok := parseDWSAuthStatusJSON("/bin/dws", rawStatus)
	if !ok || !st.Ready || st.UserName != "冯彰显" || st.UserID != "u_123" {
		t.Fatalf("parseDWSAuthStatusJSON failed to extract user info: ok=%v st=%+v", ok, st)
	}
	eff := EffectiveDingTalkSelfAliases(domain.AppSettings{DingTalkSelfAliases: []string{"老冯", "冯彰显"}}, st)
	if len(eff) != 2 || eff[0] != "老冯" || eff[1] != "冯彰显" {
		t.Fatalf("EffectiveDingTalkSelfAliases dedupe mismatch: %+v", eff)
	}

	// 2. AuthorizeDidaOAuthWithHooks keeps loopback alive when openBrowser fails & completes on manual open
	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{
			"authorization_endpoint": srv.URL + "/oauth/authorize",
			"token_endpoint":         srv.URL + "/oauth/token",
			"registration_endpoint":  srv.URL + "/oauth/register",
		})
	})
	mux.HandleFunc("/oauth/register", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"client_id": "dyn-fallback-1"})
	})
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-fallback-ok", "expires_in": 3600})
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	var hookURL string
	var hookOpenErr error
	res, err := AuthorizeDidaOAuthWithHooks(context.Background(), srv.URL, func(string) error {
		return errors.New("simulated browser launch error")
	}, func(authURL string, openErr error) {
		hookURL = authURL
		hookOpenErr = openErr
		u, _ := url.Parse(authURL)
		q := u.Query()
		cb := q.Get("redirect_uri") + "?code=manual-code&state=" + url.QueryEscape(q.Get("state"))
		go func() {
			if resp, gErr := http.Get(cb); gErr == nil && resp != nil {
				_ = resp.Body.Close()
			}
		}()
	})
	if err != nil {
		t.Fatalf("AuthorizeDidaOAuthWithHooks should succeed via manual fallback: %v", err)
	}
	if hookURL == "" || hookOpenErr == nil {
		t.Fatalf("expected hookURL & openErr, got url=%q err=%v", hookURL, hookOpenErr)
	}
	if res.AccessToken != "tok-fallback-ok" {
		t.Fatalf("unexpected access token: %+v", res)
	}

	// 3. CancelDidaOAuth aborts an in-flight wait immediately with ErrDidaOAuthCancelled
	doneCh := make(chan error, 1)
	go func() {
		_, cErr := AuthorizeDidaOAuthWithHooks(context.Background(), srv.URL, func(string) error {
			return nil
		}, func(string, error) {
			go func() {
				time.Sleep(30 * time.Millisecond)
				CancelDidaOAuth()
			}()
		})
		doneCh <- cErr
	}()
	select {
	case cErr := <-doneCh:
		if !errors.Is(cErr, ErrDidaOAuthCancelled) {
			t.Fatalf("expected ErrDidaOAuthCancelled, got %v", cErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("CancelDidaOAuth did not abort in-flight wait promptly")
	}
}

func TestTimeRangeTimezoneAndFilterPruning(t *testing.T) {
	// 1. Timezone parsing: +0800 must NOT shift by +8h (regression for 18:00+0800 -> 11-29 02:00 bug)
	lt, ok := parseSourceTime("2026-11-28T18:00:00+0800")
	if !ok || lt.Year() != 2026 || lt.Month() != 11 || lt.Day() != 28 || lt.Hour() != 18 || lt.Minute() != 0 {
		t.Fatalf("unexpected parsed +0800 time: ok=%v t=%v", ok, lt)
	}
	// Cross-year dates preserve YYYY-MM-DD (never falsely shown as overdue MM-DD) and must NOT shift by +8h
	nextYear := time.Now().Year() + 1
	if got := formatShortDue(fmt.Sprintf("%d-01-18T00:00:00+0800", nextYear)); got != fmt.Sprintf("%d-01-18", nextYear) {
		t.Fatalf("expected %d-01-18 (not %d-01-18 08:00), got %q", nextYear, nextYear, got)
	}
	curYear := time.Now().Year()
	if got := formatShortDue(fmt.Sprintf("%d-01-18T00:00:00+0800", curYear)); got != fmt.Sprintf("%d-01-18", curYear) {
		t.Fatalf("expected same-year %d-01-18 (not 01-18 08:00), got %q", curYear, got)
	}

	// 2. Dida client-side time-window guard: "today" rejects 2027-01-18 while keeping spanning today tasks
	startISO := "2026-11-28T00:00:00+08:00"
	endISO := "2026-11-28T23:59:59+08:00"
	if didaTaskMatchesWindow("2027-01-16T00:00:00+0800", "2027-01-18T00:00:00+0800", startISO, endISO) {
		t.Fatalf("expected 2027-01-18 task to be excluded by today window")
	}
	if !didaTaskMatchesWindow("2026-11-27T09:00:00+0800", "2026-11-28T18:00:00+0800", startISO, endISO) {
		t.Fatalf("expected task due today (2026-11-28 18:00) to match today window")
	}
	if didaTaskMatchesWindow("", "", startISO, endISO) {
		t.Fatalf("expected undated task to be excluded when explicit time window is active")
	}

	// 3. Yunxiao closed status detection covers 已修复 / 开发完成 / 无需修复 / 暂不修复 / 重复缺陷 / 无法重现
	for _, st := range []string{"已完成", "已关闭", "已修复", "开发完成", "无需修复", "暂不修复", "重复缺陷", "无法重现"} {
		if !isYunxiaoClosedStatus(st) {
			t.Fatalf("expected %q to be treated as closed", st)
		}
	}
	for _, st := range []string{"待处理", "待确认", "处理中", "开发中", "再次打开", "待验收"} {
		if isYunxiaoClosedStatus(st) {
			t.Fatalf("expected %q to remain open", st)
		}
	}
	// Multi-select Yunxiao status filtering
	sel := []string{"待确认", "待处理", "处理中", "再次打开"}
	if !matchesYunxiaoStatusFilter("custom", sel, "", "处理中", "100010") {
		t.Fatalf("expected 处理中 to match selected statuses")
	}
	if matchesYunxiaoStatusFilter("custom", sel, "", "已修复", "29") {
		t.Fatalf("expected 已修复 to be excluded by selected statuses")
	}
	if matchesYunxiaoStatusFilter("open", nil, "", "已修复", "29") {
		t.Fatalf("expected 已修复 to be excluded in default open scope")
	}

	// 4. Syncer prunes stale Dida inbox<userId> task when Complete==true and restores it when filter widens
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()
	dida := &fakeAdapter{
		id:   "dida365",
		name: "滴答清单",
		items: []domain.Task{
			{Source: domain.SourceDida, ExternalID: "future-1", SourceProjectID: "inbox1019626551", SourceProject: "收集箱", Title: "明年夏宇结婚", DueAt: "01-18"},
			{Source: domain.SourceDingTalkDida, ExternalID: "today-1", SourceProjectID: "proj-work", SourceProject: "问题排查", Title: "今日排查", DueAt: "今日"},
		},
	}
	syncer := NewSyncer(st, dida)
	cfg := domain.DefaultSettings()
	syncer.SyncAll(ctx, cfg)

	// Narrow filter -> adapter only returns today-1 (with FetchedProjects={"proj-work": true}, NOT "inbox1019626551")
	dida.items = []domain.Task{
		{Source: domain.SourceDingTalkDida, ExternalID: "today-1", SourceProjectID: "proj-work", SourceProject: "问题排查", Title: "今日排查", DueAt: "今日"},
	}
	syncer.SyncAll(ctx, cfg)
	fAfter, _ := st.FindByExternalID(ctx, domain.SourceDida, "future-1")
	if fAfter == nil || fAfter.Status != domain.StatusArchived {
		t.Fatalf("expected stale inbox1019626551 task to be archived on complete sync, got %+v", fAfter)
	}

	// Widen filter back -> future-1 returns and MUST automatically restore to StatusInbox!
	dida.items = append(dida.items, domain.Task{
		Source: domain.SourceDida, ExternalID: "future-1", SourceProjectID: "inbox1019626551", SourceProject: "收集箱", Title: "明年夏宇结婚", DueAt: "01-18",
	})
	syncer.SyncAll(ctx, cfg)
	fRestored, _ := st.FindByExternalID(ctx, domain.SourceDida, "future-1")
	if fRestored == nil || fRestored.Status != domain.StatusInbox {
		t.Fatalf("expected archived task to restore to inbox when filter widens, got %+v", fRestored)
	}
}

func TestYunxiaoCommentNoSilentLocalDrift(t *testing.T) {
	ctx := context.Background()
	yx := &YunxiaoAdapter{}
	task := domain.Task{Source: domain.SourceYunxiao, SourceOrgID: "org-1", ExternalID: "wi-1"}
	cfg := domain.DefaultSettings()

	if _, _, _, err := yx.UpdateComment(ctx, cfg, task, "1964584", "新内容"); err == nil {
		t.Fatalf("expected UpdateComment to return explicit error instead of silent local drift")
	}
	if _, _, err := yx.DeleteComment(ctx, cfg, task, "1964584"); err == nil {
		t.Fatalf("expected DeleteComment to return explicit error instead of silent local deletion")
	}
}

func TestDingTalkNativeScheduleFilterAndTriage(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	// 2026-11-28 is Saturday; 2026-11-30 is Monday
	sat1938 := time.Date(2026, 11, 28, 19, 38, 0, 0, loc)
	mon1030 := time.Date(2026, 11, 30, 10, 30, 0, 0, loc)
	mon2300 := time.Date(2026, 11, 30, 23, 0, 0, 0, loc)

	cfg := domain.DefaultSettings()
	cfg.DingTalkActiveDays = []int{1, 2, 3, 4, 5}
	cfg.DingTalkStartTime = "09:00"
	cfg.DingTalkEndTime = "22:00"
	cfg.DingTalkAtMeAlways = true
	cfg.DingTalkWatchGroups = []string{"研发沟通群"}

	// 1. Schedule gate: Mon 10:30 active, Sat 19:38 inactive, Mon 23:00 inactive
	if !IsDingTalkActiveTime(cfg, mon1030) {
		t.Fatalf("expected Monday 10:30 to be inside Mon-Fri 09:00-22:00")
	}
	if IsDingTalkActiveTime(cfg, sat1938) {
		t.Fatalf("expected Saturday 19:38 to be outside Mon-Fri schedule")
	}
	if IsDingTalkActiveTime(cfg, mon2300) {
		t.Fatalf("expected Monday 23:00 to be outside 09:00-22:00")
	}
	// Enabling Saturday (6) makes Sat 19:38 active!
	cfgSat := cfg
	cfgSat.DingTalkActiveDays = []int{1, 2, 3, 4, 5, 6}
	if !IsDingTalkActiveTime(cfgSat, sat1938) {
		t.Fatalf("expected Saturday 19:38 to be active when Saturday is selected")
	}

	// Default schedule window is all-day (00:00-24:00), and legacy 00:00-23:59 also covers 23:59:30 cleanly
	defCfg := domain.DefaultSettings()
	if !IsDingTalkAllDayWindow(defCfg.DingTalkStartTime, defCfg.DingTalkEndTime) {
		t.Fatalf("expected DefaultSettings DingTalk window to be all-day, got %s-%s", defCfg.DingTalkStartTime, defCfg.DingTalkEndTime)
	}
	mon2359 := time.Date(2026, 11, 30, 23, 59, 30, 0, loc)
	if !IsDingTalkActiveTime(defCfg, mon2359) {
		t.Fatalf("expected default all-day window to include 23:59:30 on weekday")
	}
	legacyAllDay := defCfg
	legacyAllDay.DingTalkActiveDays = []int{1, 2, 3, 4, 5, 6, 7}
	legacyAllDay.DingTalkStartTime = "00:00"
	legacyAllDay.DingTalkEndTime = "23:59"
	if !IsDingTalkActiveTime(legacyAllDay, mon2359) {
		t.Fatalf("expected legacy 00:00-23:59 window to cover 23:59:30 as all-day")
	}
	if got := FormatDingTalkScheduleSummary(legacyAllDay); got != "每天 全天" {
		t.Fatalf("expected FormatDingTalkScheduleSummary = '每天 全天', got %q", got)
	}
	if got := FormatDingTalkScheduleSummary(defCfg); got != "周一至周五 全天（@我全天候）" {
		t.Fatalf("expected weekday all-day summary, got %q", got)
	}

	// 2. Event filtering: @me passes on Saturday when DingTalkAtMeAlways=true, blocked when false
	atMeta := DingTalkEventMeta{MsgID: "m1", CID: "cid1", ConvName: "研发沟通群", Sender: "Protea", Text: "@张工 看下推荐流"}
	if eff, ok := ShouldAcceptDingTalkEvent("at-me", atMeta, cfg, nil, false, sat1938); !ok || eff != "at-me" {
		t.Fatalf("expected @me to pass 24/7 when DingTalkAtMeAlways=true")
	}
	cfgNoAlways := cfg
	cfgNoAlways.DingTalkAtMeAlways = false
	if _, ok := ShouldAcceptDingTalkEvent("at-me", atMeta, cfgNoAlways, nil, false, sat1938); ok {
		t.Fatalf("expected @me to respect active schedule when DingTalkAtMeAlways=false")
	}

	// Watch group passes during active hours, blocked on Saturday when Sat not selected
	grpMeta := DingTalkEventMeta{MsgID: "m2", CID: "cid1", ConvName: "研发沟通群", Sender: "Protea", Text: "麻烦排查下社区曝光问题"}
	if _, ok := ShouldAcceptDingTalkEvent("group", grpMeta, cfg, nil, false, sat1938); ok {
		t.Fatalf("expected group msg on Saturday to be blocked when Sat not in active days")
	}
	if eff, ok := ShouldAcceptDingTalkEvent("group", grpMeta, cfgSat, nil, false, sat1938); !ok || eff != "group" {
		t.Fatalf("expected watch-group msg to pass on Saturday when Sat is enabled")
	}

	// Bot & alert keywords + ignoreUsers + blockAtMeIgnored + watchSelfReply
	botMeta := DingTalkEventMeta{MsgID: "m3", CID: "cid1", ConvName: "项目开发沟通群", Sender: "后台监控告警", Text: "告警", IsBot: false}
	if _, ok := ShouldAcceptDingTalkEvent("group", botMeta, cfgSat, nil, false, sat1938); ok {
		t.Fatalf("expected alert/monitor sender to be filtered out by ignore keywords")
	}
	cfgBlk := cfgSat
	cfgBlk.DingTalkIgnoreUsers = []string{"测试机器人"}
	cfgBlk.DingTalkBlockAtMeIgnored = true
	if _, ok := ShouldAcceptDingTalkEvent("at-me", DingTalkEventMeta{MsgID: "m4", CID: "cid1", Sender: "测试机器人", Text: "@我"}, cfgBlk, nil, false, sat1938); ok {
		t.Fatalf("expected @me from ignored user to be blocked when DingTalkBlockAtMeIgnored=true")
	}
	cfgNoSelf := cfgSat
	cfgNoSelf.DingTalkWatchSelfReply = false
	if _, ok := ShouldAcceptDingTalkEvent("self-reply", DingTalkEventMeta{MsgID: "m5", CID: "cid1", Sender: "张工", Text: "已修复上线", IsSelf: true}, cfgNoSelf, map[string]bool{"cid1": true}, true, sat1938); ok {
		t.Fatalf("expected self-reply to be skipped when DingTalkWatchSelfReply=false")
	}

	// 3. Triage JSON parsing & body formatting
	rawJSON := "```json\n{\"action\":\"create\",\"reason\":\"明确要求排查\",\"title\":\"排查社区推荐曝光异常\",\"category\":\"问题排查\",\"priority\":5,\"due\":\"2026-11-30 18:00\",\"todoSummary\":\"排查推荐流曝光为 0 的原因\",\"acceptance\":\"恢复正常曝光\"}\n```"
	dec, err := parseDingTalkTriageJSON(rawJSON)
	if err != nil || dec.Action != "create" || dec.Priority != 5 || dec.Title != "排查社区推荐曝光异常" {
		t.Fatalf("parseDingTalkTriageJSON failed: err=%v dec=%+v", err, dec)
	}
	body := FormatDingTalkTaskBody(atMeta, dec)
	if !strings.Contains(body, "dingtalk:cid1:m1") || !strings.Contains(body, "验收：恢复正常曝光") {
		t.Fatalf("unexpected formatted DingTalk body: %s", body)
	}
}

func TestDiffRemoteComments(t *testing.T) {
	prev := []domain.TaskComment{
		{ID: "101", Author: "林工", Content: "请核查线上日志", IsMine: false},
		{ID: "102", Author: "张工", Content: "正在排查中", IsMine: true},
	}
	// 1. Identical -> unchanged
	if ch, a, _, _ := DiffRemoteComments(prev, prev); ch || a != "" {
		t.Fatalf("expected identical comments to report changed=false, got ch=%v a=%q", ch, a)
	}
	// 2. Teammate edits existing comment -> changed=true, kind="edited"
	edited := []domain.TaskComment{
		{ID: "101", Author: "林工", Content: "请核查线上日志（已补充复现账号）", IsMine: false},
		{ID: "102", Author: "张工", Content: "正在排查中", IsMine: true},
	}
	if ch, a, k, sn := DiffRemoteComments(prev, edited); !ch || a != "林工" || k != "edited" || !strings.Contains(sn, "复现账号") {
		t.Fatalf("expected teammate edit detection, got ch=%v a=%q k=%q sn=%q", ch, a, k, sn)
	}
	// 3. Teammate posts new comment -> changed=true, kind="new"
	added := append(append([]domain.TaskComment(nil), prev...), domain.TaskComment{ID: "103", Author: "陈念鹏", Content: "客户端已发包", IsMine: false})
	if ch, a, k, _ := DiffRemoteComments(prev, added); !ch || a != "陈念鹏" || k != "new" {
		t.Fatalf("expected teammate new comment detection, got ch=%v a=%q k=%q", ch, a, k)
	}
	// 4. Own comment edited externally -> changed=true, no self notification
	ownEdit := []domain.TaskComment{
		prev[0],
		{ID: "102", Author: "张工", Content: "已定位根因并修复", IsMine: true},
	}
	if ch, a, _, _ := DiffRemoteComments(prev, ownEdit); !ch || a != "" {
		t.Fatalf("expected own edit to update silently without self notification, got ch=%v a=%q", ch, a)
	}
}

func TestInstallDWSFromMockReleaseZip(t *testing.T) {
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	fw, err := zw.Create("dws-windows-amd64/dws.exe")
	if err != nil {
		t.Fatalf("zip create: %v", err)
	}
	_, _ = fw.Write([]byte("MOCK_DWS_BINARY_PAYLOAD"))
	_ = zw.Close()

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/latest" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v1.0.99",
				"assets": []map[string]any{
					{"name": "dws-windows-amd64.zip", "browser_download_url": srv.URL + "/dws-windows-amd64.zip"},
					{"name": "dws-windows-arm64.zip", "browser_download_url": srv.URL + "/dws-windows-amd64.zip"},
				},
			})
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		_, _ = w.Write(zipBuf.Bytes())
	}))
	defer srv.Close()

	origAPIs := dwsReleaseAPIs
	dwsReleaseAPIs = []struct {
		name string
		url  string
	}{{name: "Mock Mirror", url: srv.URL + "/latest"}}
	defer func() { dwsReleaseAPIs = origAPIs }()

	root := t.TempDir()
	res, err := InstallDWS(context.Background(), root)
	if err != nil {
		t.Fatalf("InstallDWS failed: %v", err)
	}
	wantPath := filepath.Join(root, "bin", "dws.exe")
	if res.Path != wantPath || res.Version != "v1.0.99" {
		t.Fatalf("unexpected InstallDWS result: %+v", res)
	}
	got, err := os.ReadFile(wantPath)
	if err != nil || string(got) != "MOCK_DWS_BINARY_PAYLOAD" {
		t.Fatalf("unexpected extracted dws.exe content: err=%v len=%d", err, len(got))
	}
}

func TestInstallDWSFromTarGzAndAssetSelection(t *testing.T) {
	// Verify real official asset preference per OS/arch (.tar.gz on macOS/Linux, .zip on Windows)
	macArm := dwsReleaseAssetCandidates("darwin", "arm64")
	if len(macArm) < 2 || macArm[0] != "dws-darwin-arm64.tar.gz" {
		t.Fatalf("expected darwin/arm64 to prefer dws-darwin-arm64.tar.gz, got %v", macArm)
	}
	winAmd := dwsReleaseAssetCandidates("windows", "amd64")
	if len(winAmd) != 1 || winAmd[0] != "dws-windows-amd64.zip" {
		t.Fatalf("expected windows/amd64 to prefer dws-windows-amd64.zip, got %v", winAmd)
	}
	linArm := dwsReleaseAssetCandidates("linux", "arm64")
	if len(linArm) < 2 || linArm[0] != "dws-linux-arm64.tar.gz" {
		t.Fatalf("expected linux/arm64 to prefer dws-linux-arm64.tar.gz, got %v", linArm)
	}

	// Verify real .tar.gz archive extraction (matching official macOS release layout dws-darwin-arm64/dws)
	tmpDir := t.TempDir()
	tgzPath := filepath.Join(tmpDir, "dws-darwin-arm64.tar.gz")
	f, err := os.Create(tgzPath)
	if err != nil {
		t.Fatal(err)
	}
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	payload := []byte("#!/bin/sh\necho dws-mac-mock\n")
	if err := tw.WriteHeader(&tar.Header{
		Name:     "dws-darwin-arm64/dws",
		Mode:     0o755,
		Size:     int64(len(payload)),
		Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(payload); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gw.Close()
	_ = f.Close()

	target := filepath.Join(tmpDir, "bin", "dws")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := extractDWSFromArchive(tgzPath, "dws-darwin-arm64.tar.gz", target); err != nil {
		t.Fatalf("extractDWSFromArchive(.tar.gz) failed: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("unexpected extracted macOS dws payload: err=%v got=%q", err, string(got))
	}
}

func TestAuditFixesSources(t *testing.T) {
	// 1. P0-1: Native DingTalk task (externalId="dingtalk:...") must NOT be archived by Dida365 complete sync
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	if err := st.SaveTask(ctx, domain.Task{
		ID:         "dt_native_1",
		Source:     domain.SourceDingTalkDida,
		ExternalID: "dingtalk:cid-abc:msg-123",
		Title:      "星舵原生直收待办",
		Status:     domain.StatusInbox,
	}); err != nil {
		t.Fatalf("SaveTask native dt: %v", err)
	}
	if err := st.SaveTask(ctx, domain.Task{
		ID:         "dt_dida_owned",
		Source:     domain.SourceDingTalkDida,
		ExternalID: "65f1234567890abcdef",
		Title:      "旧滴答同步待办",
		Status:     domain.StatusInbox,
	}); err != nil {
		t.Fatalf("SaveTask dida owned: %v", err)
	}
	dida := &fakeAdapter{id: "dida365", name: "滴答清单", items: nil}
	syncer := NewSyncer(st, dida)
	syncer.SyncAll(ctx, domain.DefaultSettings())

	nativeAfter, _ := st.GetTask(ctx, "dt_native_1")
	if nativeAfter == nil || nativeAfter.Status != domain.StatusInbox {
		t.Fatalf("native DingTalk task must remain inbox after Dida sync, got %+v", nativeAfter)
	}
	didaAfter, _ := st.GetTask(ctx, "dt_dida_owned")
	if didaAfter == nil || didaAfter.Status != domain.StatusArchived {
		t.Fatalf("Dida-owned task missing from complete sync should be archived, got %+v", didaAfter)
	}

	// 2. P1-5: DiffRemoteComments stability when remote comments have empty ID
	anon := []domain.TaskComment{{ID: "", Author: "张三", CreatedAt: "11-28 10:00", Content: "已复现"}}
	if changed, author, _, _ := DiffRemoteComments(anon, anon); changed || author != "" {
		t.Fatalf("identical empty-ID comments must not trigger diff/notification: changed=%v author=%q", changed, author)
	}
	anon2 := append(append([]domain.TaskComment(nil), anon...), domain.TaskComment{ID: "", Author: "李四", CreatedAt: "11-28 10:05", Content: "补充截图"})
	if changed, author, kind, _ := DiffRemoteComments(anon, anon2); !changed || author != "李四" || kind != "new" {
		t.Fatalf("expected new empty-ID comment detection, got changed=%v author=%q kind=%q", changed, author, kind)
	}

	// 3. P1-5: MCP mutating tool detection prevents unsafe blind retry
	for _, mut := range []string{"create_task", "dida__update_task", "delete_work_item", "complete_task", "add_comment"} {
		if !isMutatingMCPTool(mut) {
			t.Fatalf("expected %q to be classified as mutating MCP tool", mut)
		}
	}
	for _, ro := range []string{"list_projects", "yunxiao__get_work_item", "search_task"} {
		if isMutatingMCPTool(ro) {
			t.Fatalf("expected %q to be classified as read-only MCP tool", ro)
		}
	}

	// 4. P1-7: extractJSONBlob handles both JSON arrays and objects after CLI noise
	arrBlob := extractJSONBlob([]byte("warning: update available\n[{\"id\":1},{\"id\":2}]"))
	if !strings.HasPrefix(string(arrBlob), "[") {
		t.Fatalf("expected JSON array prefix, got %q", string(arrBlob))
	}
	objBlob := extractJSONBlob([]byte("debug line\n{\"ok\":true,\"items\":[1]}"))
	if !strings.HasPrefix(string(objBlob), "{") {
		t.Fatalf("expected JSON object prefix, got %q", string(objBlob))
	}

	// 5. P1-9: toDidaISO preserves exact instant when converting UTC RFC3339 to local offset
	gotISO := toDidaISO("2026-11-28T00:00:00Z")
	parsed, err := time.Parse("2006-01-02T15:04:05-0700", gotISO)
	if err != nil {
		t.Fatalf("toDidaISO produced invalid format %q: %v", gotISO, err)
	}
	wantUTC := time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)
	if !parsed.Equal(wantUTC) {
		t.Fatalf("toDidaISO shifted instant: got %v (%q), want %v", parsed.UTC(), gotISO, wantUTC)
	}

	// 6. Comment chronological timestamp parsing (epoch ms, ISO, short MM-DD HH:MM)
	t1 := parseTimestampMs("11-28 17:20")
	t2 := parseTimestampMs("11-28 19:36")
	t3 := parseTimestampMs("11-28 20:57")
	if !(t1 > 0 && t1 < t2 && t2 < t3) {
		t.Fatalf("expected chronological ordering t1<t2<t3, got %d, %d, %d", t1, t2, t3)
	}
	if ms := parseTimestampMs(float64(1732785600000)); ms != 1732785600000 {
		t.Fatalf("expected epoch ms float64 parsed verbatim, got %d", ms)
	}
}

func TestDingTalkDualChannelHelpers(t *testing.T) {
	// 1. Snake_case NDJSON fields from `dws event +listen-im` (create_time, conversation_id, message_id)
	ev := map[string]any{
		"conversation_id":        "cid5+wmyNPkJq5fnpwZnPrLLA==",
		"conversation_name":      "OONA 开发沟通群",
		"message_id":             "msgPUBBPrcBvHuUOUyDmRydWw==",
		"sender_name":            "Protea",
		"sender_open_dingtalk_id": "DiiH06BB6nMxeRKVdpMSF0X56I1d49awr3",
		"create_time":            "2026-11-30 08:59:49",
		"content":                "@冯彰显 确认下 1.2 提测时间哈",
	}
	meta := ExtractDingTalkEventMeta(ev, []string{"冯彰显"}, "DbwAqRFcUBN9QQiP2ymTxMTf42XlguFf61")
	if meta.CID != "cid5+wmyNPkJq5fnpwZnPrLLA==" || meta.MsgID != "msgPUBBPrcBvHuUOUyDmRydWw==" || meta.ConvName != "OONA 开发沟通群" || meta.CreatedAt != "2026-11-30 08:59:49" {
		t.Fatalf("ExtractDingTalkEventMeta missed snake_case fields: %+v", meta)
	}

	// 2. ParseDingTalkTime parses local SQL, RFC3339, and Unix ms
	if tm, ok := ParseDingTalkTime("2026-11-30 08:59:49"); !ok || tm.Hour() != 8 || tm.Minute() != 59 {
		t.Fatalf("ParseDingTalkTime failed local format: ok=%v tm=%v", ok, tm)
	}
	if tm, ok := ParseDingTalkTime("2026-11-30T09:08:43+08:00"); !ok || tm.Minute() != 8 {
		t.Fatalf("ParseDingTalkTime failed RFC3339: ok=%v tm=%v", ok, tm)
	}
	if _, ok := ParseDingTalkTime("1795999189000"); !ok {
		t.Fatalf("ParseDingTalkTime failed unix ms")
	}

	// 3. ParseDingTalkRecentConversations decodes both direct and group chats
	rawRecent := []byte(`{"ok":true,"data":{"conversations":[{"conversationId":"cidDM1","name":"Protea","type":"direct","latestMessageTime":"2026-11-30T09:05:00+08:00"},{"conversationId":"cidGRP1","name":"OONA 开发沟通群","type":"group","latestMessageTime":"2026-11-30T09:08:43+08:00"}]}}`)
	convs := ParseDingTalkRecentConversations(rawRecent)
	if len(convs) != 2 || convs[0].Type != "direct" || convs[0].CID != "cidDM1" || convs[1].Type != "group" || convs[1].Name != "OONA 开发沟通群" {
		t.Fatalf("ParseDingTalkRecentConversations unexpected result: %+v", convs)
	}

	// 4. Active todo group matching by channel name ("name:<group>") when CID anchor wasn't stored yet
	cfg := domain.DefaultSettings()
	cfg.DingTalkActiveDays = []int{1, 2, 3, 4, 5}
	cfg.DingTalkStartTime = "09:00"
	cfg.DingTalkEndTime = "22:00"
	mon1030 := time.Date(2026, 11, 30, 10, 30, 0, 0, time.Local)
	active := map[string]bool{"name:OONA 开发沟通群": true}
	grpMeta := DingTalkEventMeta{MsgID: "m99", CID: "cidOther", ConvName: "OONA 开发沟通群", Sender: "Protea", Text: "今天加个 1.1.1 的 debug 包"}
	if eff, ok := ShouldAcceptDingTalkEvent("group", grpMeta, cfg, active, false, mon1030); !ok || eff != "group" {
		t.Fatalf("expected active todo group to match via name:<ConvName>, got eff=%q ok=%v", eff, ok)
	}

	// 5. toDidaISO must convert relative Chinese due labels ("今日", "明日") to valid Dida ISO timestamps
	// so Dida365 filter_tasks(today) never excludes newly created DingTalk tasks and auto-archives them!
	if iso := toDidaISO("今日"); iso == "" || !strings.Contains(iso, "23:59:00") {
		t.Fatalf("toDidaISO(\"今日\") failed, got %q", iso)
	}
	if iso := toDidaISO("明日"); iso == "" || !strings.Contains(iso, "23:59:00") {
		t.Fatalf("toDidaISO(\"明日\") failed, got %q", iso)
	}

	// 6. DingTalk embedded media/video/file extraction (image, video, file, plain dws `[文件] name fileId: id`) & anchor parsing
	sampleDesc := "[图片消息](mediaId=@lQLPImg1) [图片消息](mediaId=$iwEImg2) [视频消息](mediaId=@lQLPVid2) [需求文档.pdf](fileId=file_9988)\n[文件] spec-v2.html fileId: fidPlain123\ndingtalk:cidOONA==:msgXYZ=="
	refs := ExtractDingTalkMediaRefs(sampleDesc)
	if len(refs) != 5 || refs[0].Kind != "image" || refs[0].ResourceID != "@lQLPImg1" ||
		refs[1].Kind != "image" || refs[1].ResourceID != "$iwEImg2" ||
		refs[2].Kind != "video" || refs[2].ResourceID != "@lQLPVid2" ||
		refs[3].Kind != "file" || refs[3].IDType != "fileId" || refs[3].ResourceID != "file_9988" ||
		refs[4].Kind != "file" || refs[4].IDType != "fileId" || refs[4].ResourceID != "fidPlain123" || refs[4].Label != "spec-v2.html" {
		t.Fatalf("ExtractDingTalkMediaRefs unexpected: %+v", refs)
	}
	cid, mid := ExtractDingTalkAnchor(domain.Task{Description: sampleDesc})
	if cid != "cidOONA==" || mid != "msgXYZ==" {
		t.Fatalf("ExtractDingTalkAnchor failed: cid=%q mid=%q", cid, mid)
	}

	// 7. ParseDingTalkFromDida must preserve multi-line `要做` and `原话` (with mediaId tokens) AND bare `钉钉 · 群名` header
	body := FormatDingTalkTaskBody(DingTalkEventMeta{
		CID:       "cid5+wmy==",
		MsgID:     "msgNMH==",
		ConvName:  "OONA 开发沟通群",
		Sender:    "伍娟娟",
		CreatedAt: "2026-11-30 09:56",
		Text:      "[图片消息](mediaId=@lQLPImg1)麻烦确认一下提测时间",
	}, DingTalkTriageDecision{
		Title:       "提供 V1.2 需求提测时间",
		TodoSummary: "待提测范围确认后反馈提测时间。",
		Acceptance:  "已回复预计提测时间。",
	})
	parsed := ParseDingTalkFromDida("任务", "提供 V1.2 需求提测时间", body, []string{"钉钉待办"}, nil)
	if !parsed.IsDingTalk || parsed.Channel != "OONA 开发沟通群" || parsed.Requester != "伍娟娟" || parsed.Anchor != "dingtalk:cid5+wmy==:msgNMH==" {
		t.Fatalf("ParseDingTalkFromDida header mismatch: %+v", parsed)
	}
	fieldMap := map[string]string{}
	for _, f := range parsed.Fields {
		fieldMap[f.Key] = f.Value
	}
	if !strings.Contains(fieldMap["要做"], "反馈提测时间") {
		t.Fatalf("expected 要做 field preserved, got %+v", fieldMap)
	}
	if !strings.Contains(fieldMap["原话"], "[图片消息](mediaId=@lQLPImg1)") {
		t.Fatalf("expected 原话 field with mediaId token preserved, got %+v", fieldMap)
	}
	if !strings.Contains(fieldMap["验收"], "已回复预计提测时间") {
		t.Fatalf("expected 验收 field preserved, got %+v", fieldMap)
	}

	// 8. Multi-paragraph 原话 with blank lines, context burst (fixes `原话: ok`), resourceRefs extraction,
	//    dingtalk:// link unwrapping, and MergeSourceMedia dedup across LocalPath + RemoteID!
	evRaw := map[string]any{
		"messageId":      "msgFile1",
		"conversationId": "cidTest1",
		"senderName":     "邓俊",
		"createTime":     "2026-11-30T09:12:03+08:00",
		"msgType":        "video",
		"text":           "",
		"resourceRefs": []any{
			map[string]any{"type": "mediaId", "resourceId": "@lQLPVideo999", "kind": "video", "name": "demo.mp4"},
		},
		"quotedMessage": map[string]any{"senderName": "邵德", "text": "麻烦评估手表来电指令"},
	}
	evMeta := ExtractDingTalkEventMeta(evRaw, nil, "")
	if !evMeta.IsFileOrMedia || !strings.Contains(evMeta.Text, "[demo.mp4](mediaId=@lQLPVideo999)") || !strings.Contains(evMeta.QuotedText, "手表来电指令") {
		t.Fatalf("ExtractDingTalkEventMeta resourceRefs/quotedMessage failed: %+v", evMeta)
	}

	// Context burst rescue when trigger is short "ok" after preceding real request + image
	ctxBurst := []DingTalkEventMeta{
		{MsgID: "m1", CID: "cidDJ", Sender: "邓俊", CreatedAt: "2026-11-30 09:11:35", Text: "你最终定一下技术架构跟接口哈\n[架构图.png](mediaId=@lQLPArch1)"},
		{MsgID: "m2", CID: "cidDJ", Sender: "邓俊", CreatedAt: "2026-11-30 09:11:48", Text: "如果觉得没问题 就以我那一版为准了"},
		{MsgID: "m3", CID: "cidDJ", Sender: "邓俊", CreatedAt: "2026-11-30 09:12:03", Text: "ok"},
	}
	bodyBurst := FormatDingTalkTaskBody(ctxBurst[2], DingTalkTriageDecision{
		Title: "确定技术架构和接口", TodoSummary: "评审邓俊方案并回复结论",
	}, ctxBurst)
	parsedBurst := ParseDingTalkFromDida("需求分析", "确定技术架构和接口", bodyBurst, []string{"钉钉待办"}, nil)
	bMap := map[string]string{}
	for _, f := range parsedBurst.Fields {
		bMap[f.Key] = f.Value
	}
	if !strings.Contains(bMap["上下文"], "技术架构跟接口") || !strings.Contains(bMap["上下文"], "@lQLPArch1") {
		t.Fatalf("expected preceding burst & image preserved in 上下文, got %+v\nBODY:\n%s", bMap, bodyBurst)
	}

	// Multi-paragraph 原话 with blank line must NOT truncate paragraph 2
	multiBody := "钉钉 · OONA\nProtea · 11-30 10:00\n\n要做\n排查问题\n\n原话\n第一段说明\n\n第二段包含 [图片消息](mediaId=@lQLPKeep2)\n\ndingtalk:cid1:msg9"
	pMulti := ParseDingTalkFromDida("问题排查", "排查问题", multiBody, []string{"钉钉待办"}, nil)
	mMap := map[string]string{}
	for _, f := range pMulti.Fields {
		mMap[f.Key] = f.Value
	}
	if !strings.Contains(mMap["原话"], "第二段包含") || !strings.Contains(mMap["原话"], "@lQLPKeep2") {
		t.Fatalf("expected multi-paragraph 原话 to survive blank lines, got %+v", mMap)
	}

	// MergeSourceMedia must deduplicate disk-scanned entry against existing RemoteID entry & preserve RemoteMsgID
	mergedM := MergeSourceMedia(
		[]domain.SourceMedia{{ID: "dt_p_1", Name: "lQLPImg1234567890.png", Kind: "image", Source: "dingtalk", RemoteID: "@lQLPImg1234567890", RemoteURL: "dingtalk-media://@lQLPImg1234567890", RemoteCID: "cid1", RemoteMsgID: "msgSub99", LocalPath: `C:\tmp\lQLPImg1234567890.png`, Inline: true}},
		[]domain.SourceMedia{{ID: "dt_f_abc", Name: "lQLPImg1234567890.png", Kind: "image", Source: "dingtalk", LocalPath: `C:\tmp\lQLPImg1234567890.png`, SizeBytes: 12345}},
	)
	if len(mergedM) != 1 || mergedM[0].RemoteMsgID != "msgSub99" || !mergedM[0].Inline || mergedM[0].SizeBytes != 12345 {
		t.Fatalf("MergeSourceMedia dedup/preserve failed: %+v", mergedM)
	}

	// Explicitly watched group containing default ignore keyword ("推送") must NOT be ignored!
	cfgWatch := domain.DefaultSettings()
	cfgWatch.DingTalkWatchGroups = []string{"推送服务开发群"}
	cfgWatch.DingTalkWatchGroup = true
	cfgWatch.DingTalkActiveDays = []int{1, 2, 3, 4, 5}
	cfgWatch.DingTalkStartTime = "09:00"
	cfgWatch.DingTalkEndTime = "22:00"
	if eff, ok := ShouldAcceptDingTalkEvent("group", DingTalkEventMeta{CID: "cidPush", ConvName: "推送服务开发群", Sender: "张工", Text: "排查推送延迟"}, cfgWatch, nil, false, mon1030); !ok || eff != "group" {
		t.Fatalf("expected explicit DingTalkWatchGroups to override ignore keyword on ConvName, got eff=%q ok=%v", eff, ok)
	}
	// Manual sync off-hours (Sunday 23:00) must accept direct message with bypassSchedule=true
	sun2300 := time.Date(2026, 11, 29, 23, 0, 0, 0, time.Local)
	if eff, ok := ShouldAcceptDingTalkEventWithOptions("direct", DingTalkEventMeta{CID: "cidDM", ConvName: "张工", Sender: "张工", Text: "明早看下线上日志"}, cfgWatch, nil, false, sun2300, true); !ok || eff != "direct" {
		t.Fatalf("expected manual sync bypassSchedule=true to accept off-hours DM, got eff=%q ok=%v", eff, ok)
	}

	// 9. @所有人 / @all detection, unwatched group acceptance ("at-all"), email non-match, and offline announcement skip
	atAllMeta := ExtractDingTalkEventMeta(map[string]any{
		"messageId": "msgAll1", "conversationId": "cidRandomGroup", "conversationName": "产品研发大群",
		"senderName": "王总", "text": "@所有人 今天18点前请大家填写排期表",
	}, nil, "")
	if !atAllMeta.IsAtAll {
		t.Fatalf("expected @所有人 to set IsAtAll=true")
	}
	if eff, ok := ShouldAcceptDingTalkEvent("group", atAllMeta, cfgWatch, nil, false, mon1030); !ok || eff != "at-all" {
		t.Fatalf("expected @所有人 in unwatched group to pass as at-all, got eff=%q ok=%v", eff, ok)
	}
	emailMeta := ExtractDingTalkEventMeta(map[string]any{
		"messageId": "msgMail", "conversationId": "cidRandomGroup", "conversationName": "产品研发大群",
		"senderName": "王总", "text": "发邮件给 team@all.com 即可",
	}, nil, "")
	if emailMeta.IsAtAll {
		t.Fatalf("expected email team@all.com NOT to trigger IsAtAll")
	}
	atAllJSON := ExtractDingTalkEventMeta(map[string]any{
		"messageId": "msgAll2", "conversationId": "cidRandomGroup", "conversationName": "产品研发大群",
		"senderName": "行政", "text": "祝大家周末愉快", "isAtAll": true,
	}, nil, "")
	if !atAllJSON.IsAtAll {
		t.Fatalf("expected JSON isAtAll=true to set IsAtAll=true")
	}
	decAction := fallbackDingTalkTriage(DingTalkTriageInput{EventKind: "at-all", Meta: atAllMeta})
	if decAction.Action != "create" {
		t.Fatalf("expected actionable @所有人 to fallback create, got %+v", decAction)
	}
	decNotice := fallbackDingTalkTriage(DingTalkTriageInput{EventKind: "at-all", Meta: atAllJSON})
	if decNotice.Action != "skip" {
		t.Fatalf("expected pure announcement @所有人 to fallback skip, got %+v", decNotice)
	}
}

func TestDingTalkDMNoiseAndFallbackPrecision(t *testing.T) {
	cfg := domain.DefaultSettings()
	cfg.DingTalkWatchDirect = true
	mon1500 := time.Date(2026, 11, 30, 15, 0, 0, 0, time.Local)

	// 1. Trivial DM acks/replies are filtered out immediately when no active todo exists in that DM.
	for _, txt := range []string{"ok", "好的哈", "我先看看", "收到~", "谢谢", "对呀"} {
		if _, ok := ShouldAcceptDingTalkEvent("direct", DingTalkEventMeta{CID: "cidDM1", Sender: "李立龙", Text: txt}, cfg, nil, false, mon1500); ok {
			t.Fatalf("expected trivial DM %q to be pre-filtered", txt)
		}
	}

	// 2. Offline fallback must SKIP casual DM chatter / peer-self-action / context remarks instead of creating "处理：..." garbage!
	noiseSamples := []string{
		"我知道哈，没事，先看看接口咋用的，我再看看怎么处理哈",
		"我先看看",
		"对呀，很慢，也更消耗 token",
		"因为之前在测试环境嘛",
		"当前推荐这边写入是写到测试环境中",
	}
	for _, txt := range noiseSamples {
		dec := fallbackDingTalkTriage(DingTalkTriageInput{
			EventKind: "direct",
			Meta:      DingTalkEventMeta{CID: "cidOwen", Sender: "Owen", Text: txt},
		})
		if dec.Action != "skip" {
			t.Fatalf("expected DM noise %q to fallback skip, got %+v", txt, dec)
		}
	}

	// 3. When an open task ALREADY exists in that DM, offline fallback merges topical follow-up as progress (never creates duplicate),
	//    while unrelated new actionable DM questions still create a separate task instead of polluting the existing task.
	decMerge := fallbackDingTalkTriage(DingTalkTriageInput{
		EventKind:     "direct",
		Meta:          DingTalkEventMeta{CID: "cidOwen", Sender: "Owen", Text: "推荐算法数据库配置现在线上环境是在哪里获取呀？"},
		ExistingTasks: []domain.Task{{ID: "dt_existing", Title: "确认推荐算法数据库配置"}},
	})
	if decMerge.Action != "progress" || decMerge.TargetTaskID != "dt_existing" {
		t.Fatalf("expected DM topical follow-up with existing task to fallback progress, got %+v", decMerge)
	}
	decUnrelatedDM := fallbackDingTalkTriage(DingTalkTriageInput{
		EventKind:     "direct",
		Meta:          DingTalkEventMeta{CID: "cidOwen", Sender: "Owen", Text: "麻烦帮我开通一下飞书多维表格的编辑权限？"},
		ExistingTasks: []domain.Task{{ID: "dt_existing", Title: "确认推荐算法数据库配置"}},
	})
	if decUnrelatedDM.Action != "create" {
		t.Fatalf("expected unrelated actionable DM to fallback create instead of polluting existing task, got %+v", decUnrelatedDM)
	}

	// 4. Genuine new actionable DM question with no existing task still creates safely.
	decCreate := fallbackDingTalkTriage(DingTalkTriageInput{
		EventKind: "direct",
		Meta:      DingTalkEventMeta{CID: "cidNew", Sender: "伍娟娟", Text: "精灵ces，预计啥时候提测？给我个时间咯，"},
	})
	if decCreate.Action != "create" {
		t.Fatalf("expected genuine actionable DM to fallback create, got %+v", decCreate)
	}
}

func TestDingTalkMediaOwnerExtractionAndIndex(t *testing.T) {
	// Real dws message quoting another message's image: outer messageId != resource's true owning message-id
	raw := map[string]any{
		"messageId":      "msgOuterReply==",
		"conversationId": "cidGroup1==",
		"sender":         "冯彰显",
		"text":           "@伍娟娟 你现在两边都刷新",
		"resourceRefs": []any{
			map[string]any{
				"resourceId":     "$iwEdOwnerImg1",
				"resourceIdType": "mediaId",
				"download": map[string]any{
					"arguments": map[string]any{
						"message-id":  "msgTrueImgOwner==",
						"resource-id": "$iwEdOwnerImg1",
						"type":        "mediaId",
					},
				},
			},
		},
	}
	meta := ExtractDingTalkEventMeta(raw, nil, "")
	if meta.MediaOwners["$iwEdOwnerImg1"] != "msgTrueImgOwner==" {
		t.Fatalf("expected MediaOwners[$iwEdOwnerImg1]=msgTrueImgOwner==, got %+v", meta.MediaOwners)
	}

	exact := map[string]dtResourceOwnerHit{}
	clean := map[string]dtResourceOwnerHit{}
	indexDingTalkOwnerMessages([]map[string]any{raw}, exact, clean)
	if exact["$iwEdOwnerImg1"].MsgID != "msgTrueImgOwner==" || clean["iwEdOwnerImg1"].MsgID != "msgTrueImgOwner==" {
		t.Fatalf("expected indexDingTalkOwnerMessages to map exact & clean keys to msgTrueImgOwner==, got exact=%+v clean=%+v", exact, clean)
	}
}

func TestDingTalkChatRecordForwardedExpansion(t *testing.T) {
	docURL := "https://alidocs.dingtalk.com/i/nodes/NZQYprEoWoeG1yjGT5bYA40QJ1waOeDk?corpId=ding70528ab867da334c35c2f4657eb6378f"
	rawChatRecord := map[string]any{
		"conversationId": "cidOuterDM==",
		"createTime":     "2026-12-23 16:56:40",
		"messageId":      "msgFwdOuter==",
		"messageType":    "chatRecord",
		"sender":         "梁子实（nelson）",
		"senderId":       "u_nelson",
		"text":           "张新锋与梁子实（nelson）的聊天记录\n梁子实（nelson）:[消息]\n梁子实（nelson）:了解细节而已",
		"forwarded": []any{
			map[string]any{
				"conversationId": "cidInnerDM==",
				"createTime":     "2026-12-23 09:58:18",
				"messageId":      "msgInnerImg==",
				"messageType":    "richText",
				"sender":         "梁子实（nelson）",
				"text":           "[图片消息](mediaId=@lQLPFwdImg1)顺便问一下 这个后来确认是以什么方式确认的",
				"resourceRefs": []any{
					map[string]any{
						"resourceId":     "@lQLPFwdImg1",
						"resourceIdType": "mediaId",
						"download": map[string]any{
							"arguments": map[string]any{
								"message-id":  "msgInnerImg==",
								"resource-id": "@lQLPFwdImg1",
								"type":        "mediaId",
							},
						},
					},
				},
			},
			map[string]any{
				"conversationId": "cidInnerDM==",
				"createTime":     "2026-12-23 16:48:29",
				"messageId":      "msgInnerDoc==",
				"messageType":    "interactiveCard",
				"sender":         "张新锋",
				"text":           "OONA-相似款推荐连刷-算法、接口与运维说明\n创建者：张新锋\n![image](https://img.alicdn.com/imgextra/i4/O1CN016ONypJoATGD0C5Gi_!!6000000006787-2-tps-96-96.png)\n[" + docURL + "](" + docURL + ")",
			},
			map[string]any{
				"conversationId": "cidInnerDM==",
				"createTime":     "2026-12-23 16:51:12",
				"messageId":      "msgInnerAsk==",
				"messageType":    "text",
				"sender":         "梁子实（nelson）",
				"text":           "POST /api/recsys/feature-sync/backfill 这个是不一样的接口 现在需不需要我调用",
			},
		},
	}
	meta := ExtractDingTalkEventMeta(rawChatRecord, nil, "")
	if !meta.IsForwarded || meta.ForwardedCount != 3 {
		t.Fatalf("expected IsForwarded=true ForwardedCount=3, got isFwd=%v cnt=%d", meta.IsForwarded, meta.ForwardedCount)
	}
	if strings.Contains(meta.Text, ":[消息]") {
		t.Fatalf("expected broken [消息] preview to be replaced by expanded forwarded messages:\n%s", meta.Text)
	}
	for _, want := range []string{
		"[转发聊天记录 · 张新锋与梁子实（nelson）的聊天记录（共 3 条）]",
		"顺便问一下 这个后来确认是以什么方式确认的",
		docURL,
		"POST /api/recsys/feature-sync/backfill",
	} {
		if !strings.Contains(meta.Text, want) {
			t.Fatalf("expanded forwarded text missing %q:\n%s", want, meta.Text)
		}
	}
	if meta.MediaOwners["@lQLPFwdImg1"] != "msgInnerImg==" {
		t.Fatalf("expected MediaOwners to retain inner owning messageId msgInnerImg==, got %+v", meta.MediaOwners)
	}

	// Verify AI triage prompt & task body preserve forwarded content beyond 360-rune legacy cap.
	trigger := DingTalkEventMeta{
		MsgID:     "msgTrigger==",
		CID:       "cidOuterDM==",
		ConvName:  "梁子实（nelson）",
		Sender:    "梁子实（nelson）",
		CreatedAt: "2026-12-23 16:56:55",
		Text:      "这个需求今天下午才拿到完整的文档",
	}
	prompt := BuildDingTalkTriagePrompt(DingTalkTriageInput{
		EventKind:   "dm",
		Meta:        trigger,
		ContextMsgs: []DingTalkEventMeta{meta, trigger},
	})
	if !strings.Contains(prompt, "POST /api/recsys/feature-sync/backfill") || !strings.Contains(prompt, docURL) {
		t.Fatalf("expected triage prompt to retain full forwarded chat content & doc URL:\n%s", prompt)
	}
	body := FormatDingTalkTaskBodyWithContext(trigger, DingTalkTriageDecision{
		TodoSummary: "确认特征同步接口方案",
	}, []DingTalkEventMeta{meta})
	if !strings.Contains(body, "POST /api/recsys/feature-sync/backfill") || !strings.Contains(body, docURL) {
		t.Fatalf("expected task body context to retain full forwarded chat content & doc URL:\n%s", body)
	}
	parsed := ParseDingTalkFromDida("需求分析", "确认特征同步接口方案", body, []string{"钉钉待办"}, nil)
	ctxVal := ""
	for _, f := range parsed.Fields {
		if f.Key == "上下文" {
			ctxVal = f.Value
		}
	}
	if !strings.Contains(ctxVal, "POST /api/recsys/feature-sync/backfill") || !strings.Contains(ctxVal, "顺便问一下") {
		t.Fatalf("expected parsed 上下文 field to keep expanded forwarded lines cleanly, got:\n%s", ctxVal)
	}
}

func TestSyncerNoOpSyncPreservesUpdatedAt(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()
	yx := &fakeAdapter{
		id:   "yunxiao",
		name: "云效",
		items: []domain.Task{
			{Source: domain.SourceYunxiao, ExternalID: "yx-1", SourceProjectID: "p1", Title: "稳定排序任务A", SourceCreatedAt: "11-30 21:20"},
			{Source: domain.SourceYunxiao, ExternalID: "yx-2", SourceProjectID: "p1", Title: "稳定排序任务B", SourceCreatedAt: "11-30 21:20"},
		},
	}
	syncer := NewSyncer(st, yx)
	cfg := domain.DefaultSettings()
	syncer.SyncAll(ctx, cfg)
	t1Before, _ := st.FindByExternalID(ctx, domain.SourceYunxiao, "yx-1")
	t2Before, _ := st.FindByExternalID(ctx, domain.SourceYunxiao, "yx-2")
	time.Sleep(15 * time.Millisecond)

	// Re-sync identical payload: UpdatedAt MUST NOT churn!
	syncer.SyncAll(ctx, cfg)
	t1After, _ := st.FindByExternalID(ctx, domain.SourceYunxiao, "yx-1")
	t2After, _ := st.FindByExternalID(ctx, domain.SourceYunxiao, "yx-2")
	if !t1After.UpdatedAt.Equal(t1Before.UpdatedAt) || !t2After.UpdatedAt.Equal(t2Before.UpdatedAt) {
		t.Fatalf("expected no-op sync to preserve UpdatedAt: before=(%v,%v) after=(%v,%v)",
			t1Before.UpdatedAt, t2Before.UpdatedAt, t1After.UpdatedAt, t2After.UpdatedAt)
	}
}

func TestDWSAuthStatusRefreshTokenAndTransientTimeout(t *testing.T) {
	// 1. Access token expired (token_valid=false) while refresh_token_valid=true -> STILL Ready, NeedsAuth=false!
	st1, ok := parseDWSAuthStatusJSON(`C:\bin\dws.exe`, []byte(`{"authenticated":true,"token_valid":false,"refresh_token_valid":true,"corp_name":"测试公司"}`))
	if !ok || !st1.Ready || st1.NeedsAuth {
		t.Fatalf("expected refresh_token_valid=true to stay Ready without NeedsAuth, got %+v (ok=%v)", st1, ok)
	}
	// 2. Both token_valid and refresh_token_valid false -> NeedsAuth=true
	st2, ok := parseDWSAuthStatusJSON(`C:\bin\dws.exe`, []byte(`{"authenticated":true,"token_valid":false,"refresh_token_valid":false}`))
	if !ok || st2.Ready || !st2.NeedsAuth {
		t.Fatalf("expected fully expired token to set NeedsAuth=true, got %+v (ok=%v)", st2, ok)
	}
	// 3. Unauthenticated -> NeedsAuth=true
	st3, ok := parseDWSAuthStatusJSON(`C:\bin\dws.exe`, []byte(`{"authenticated":false,"token_valid":false}`))
	if !ok || st3.Ready || !st3.NeedsAuth {
		t.Fatalf("expected unauthenticated to set NeedsAuth=true, got %+v (ok=%v)", st3, ok)
	}
	// 4. Transient timeout when previously Ready preserves Ready=true (never pops fake QR login!)
	fakeBin := filepath.Join(t.TempDir(), "dws.exe")
	if err := os.WriteFile(fakeBin, []byte("stub"), 0o644); err != nil {
		t.Fatalf("write fakeBin: %v", err)
	}
	storeDWSProbeCache(domain.DWSStatus{Ready: true, Authenticated: true, Path: fakeBin, CorpName: "测试公司"}, fakeBin, 5*time.Minute)
	preserved := preserveOrMarkTransientDWS(fakeBin, fakeBin, "dws 状态检查超时，稍后自动重试")
	if !preserved.Ready || preserved.NeedsAuth || preserved.TransientError {
		t.Fatalf("expected transient timeout after Ready to preserve Ready=true, got %+v", preserved)
	}
	// 5. Cold-boot transient timeout sets TransientError=true and NeedsAuth=false (still never pops fake QR login!)
	dwsProbeMu.Lock()
	dwsProbeAt = time.Time{}
	dwsProbeStatus = domain.DWSStatus{}
	dwsProbeMu.Unlock()
	cold := preserveOrMarkTransientDWS(fakeBin, fakeBin, "dws 状态检查超时，稍后自动重试")
	if cold.Ready || cold.NeedsAuth || !cold.TransientError {
		t.Fatalf("expected cold-boot transient timeout to set TransientError=true and NeedsAuth=false, got %+v", cold)
	}
	// 6. version_check parsing: normalizes leading 'v' and surfaces UpdateAvailable accurately
	stUpd, ok := parseDWSAuthStatusJSON(`C:\bin\dws.exe`, []byte(`{"authenticated":true,"token_valid":true,"version_check":{"current":"v1.0.69","latest":"1.0.72","status":"update_available"}}`))
	if !ok || stUpd.Version != "v1.0.69" || stUpd.LatestVersion != "v1.0.72" || !stUpd.UpdateAvailable {
		t.Fatalf("expected update_available v1.0.69 -> v1.0.72, got %+v (ok=%v)", stUpd, ok)
	}
	stSame, ok := parseDWSAuthStatusJSON(`C:\bin\dws.exe`, []byte(`{"authenticated":true,"token_valid":true,"version_check":{"current":"1.0.72","latest":"v1.0.72","status":"update_available"}}`))
	if !ok || stSame.UpdateAvailable || stSame.Version != "v1.0.72" {
		t.Fatalf("expected equal versions with/without v prefix not to report UpdateAvailable, got %+v", stSame)
	}
	stCur, ok := parseDWSAuthStatusJSON(`C:\bin\dws.exe`, []byte(`{"authenticated":true,"token_valid":true,"version_check":{"current":"v1.0.72","latest":"1.0.72","status":"up_to_date"}}`))
	if !ok || stCur.UpdateAvailable || stCur.LatestVersion != "v1.0.72" {
		t.Fatalf("expected up_to_date to set UpdateAvailable=false, got %+v", stCur)
	}
}

func TestDingTalkDeduplicatesCardURLsAndBurstContext(t *testing.T) {
	docURL := "https://alidocs.dingtalk.com/i/nodes/1OQX0akWmX1PvYpXCN90EvOZ8GlDd3mE?iframeQuery=utm_medium%3Dim_card%26utm_source%3Dim"
	applyPermURL := "https://alidocs.dingtalk.com/i/u/apply-permission/dentry/1OQX0akWmX1PvYpXCN90EvOZ8GlDd3mE?mainsiteOrigin=true&card_data=%7B%22shareCardType%22%3A0%7D&embed=true"
	cardRaw := "2026-12-01-v120-backend-handoff.md\n7.2KB\n\n[" + docURL + "](" + docURL + ")\n[" + docURL + "](" + docURL + ")\n" + applyPermURL

	// 1. CleanDingTalkTextLinks collapses [url](url) duplicates and strips redundant Alidocs apply-permission button URL
	cleaned := CleanDingTalkTextLinks(cardRaw)
	if strings.Count(cleaned, docURL) != 1 {
		t.Fatalf("expected docURL exactly once, got %d:\n%s", strings.Count(cleaned, docURL), cleaned)
	}
	if strings.Contains(cleaned, "apply-permission") {
		t.Fatalf("expected redundant apply-permission button URL to be stripped:\n%s", cleaned)
	}

	// 2. Burst-merged message (m3 absorbed into m4) must NOT repeat inside 上下文, while earlier m1/m2 stay!
	ctxMsgs := []DingTalkEventMeta{
		{MsgID: "m1", CID: "cidCN", Sender: "陈念鹏", CreatedAt: "2026-12-01 18:25:00", Text: "我看一下代码确认一下"},
		{MsgID: "m2", CID: "cidCN", Sender: "陈念鹏", CreatedAt: "2026-12-01 18:26:00", Text: "[图片消息](mediaId=@lQLPJxCAc2o1I0HNAcDNBfiwLde6KOIPgrQK3ee15Ur7AA)不能哦 要在 1.2.0 加吗"},
		{MsgID: "m3", CID: "cidCN", Sender: "陈念鹏", CreatedAt: "2026-12-01 18:30:50", Text: cardRaw},
		{MsgID: "m4", CID: "cidCN", Sender: "陈念鹏", CreatedAt: "2026-12-01 18:31:00", Text: "看下把这几个点先调整一下哈"},
	}
	mergedMeta := DingTalkEventMeta{
		MsgID:        "m4",
		MergedMsgIDs: []string{"m3"},
		CID:          "cidCN",
		ConvName:     "陈念鹏",
		Sender:       "陈念鹏",
		CreatedAt:    "2026-12-01 18:31:00",
		Text:         cardRaw + "\n看下把这几个点先调整一下哈",
	}
	body := FormatDingTalkTaskBody(mergedMeta, DingTalkTriageDecision{
		Title: "调整 1.2.0 联调涉及的后端接口", TodoSummary: "查阅 1.2.0 后端交接文档并调整",
	}, ctxMsgs)
	parsed := ParseDingTalkFromDida("任务", "调整 1.2.0 联调涉及的后端接口", body, []string{"钉钉待办"}, nil)
	fMap := map[string]string{}
	for _, f := range parsed.Fields {
		fMap[f.Key] = f.Value
	}
	if strings.Count(fMap["原话"], docURL) != 1 {
		t.Fatalf("expected 原话 to contain docURL once, got:\n%s", fMap["原话"])
	}
	if strings.Contains(fMap["上下文"], "2026-12-01-v120-backend-handoff.md") || strings.Contains(fMap["上下文"], docURL) {
		t.Fatalf("expected burst-merged card NOT to repeat in 上下文, got:\n%s", fMap["上下文"])
	}
	if !strings.Contains(fMap["上下文"], "我看一下代码确认一下") || !strings.Contains(fMap["上下文"], "@lQLPJxCAc2o1I0HNAcDNBfiwLde6KOIPgrQK3ee15Ur7AA") {
		t.Fatalf("expected genuine earlier context messages to remain in 上下文, got:\n%s", fMap["上下文"])
	}

	// 3. SanitizeDingTalkFields heals pre-fix legacy tasks (duplicated URLs, truncated URL + full URL, repeated burst card in 上下文)
	legacyFields := []domain.TaskField{
		{Key: "原话", Value: "2026-12-01-v120-backend-handoff.md\n7.2KB\n\n[" + docURL + "](" + docURL + ")\n[" + docURL + "](" + docURL + ")\n\n看下把这几个点先调整一下哈\n" + applyPermURL[:90] + "...\n" + applyPermURL},
		{Key: "上下文", Value: "陈念鹏：我看一下代码确认一下\n陈念鹏：[图片消息](mediaId=@lQLP1)不能哦\n陈念鹏：2026-12-01-v120-backend-handoff.md\n7.2KB\n\n[" + docURL + "](" + docURL + ")\n[https://alidocs.dingtalk.com/i/nodes/1OQX0akWmX1PvYpXCN90EvOZ8GlDd3mE?if..."},
	}
	healed := SanitizeDingTalkFields(legacyFields)
	hMap := map[string]string{}
	for _, f := range healed {
		hMap[f.Key] = f.Value
	}
	if strings.Count(hMap["原话"], docURL) != 1 || strings.Contains(hMap["原话"], "apply-permission") {
		t.Fatalf("expected legacy 原话 to be healed cleanly, got:\n%s", hMap["原话"])
	}
	if strings.Contains(hMap["上下文"], "2026-12-01-v120-backend-handoff.md") || strings.Contains(hMap["上下文"], "1OQX0akWmX1PvYpXCN90EvOZ8GlDd3mE") {
		t.Fatalf("expected legacy duplicate card entry stripped from 上下文, got:\n%s", hMap["上下文"])
	}
	if !strings.Contains(hMap["上下文"], "我看一下代码确认一下") || !strings.Contains(hMap["上下文"], "@lQLP1") {
		t.Fatalf("expected genuine legacy context entries preserved, got:\n%s", hMap["上下文"])
	}
}

func TestSyncerSuppressesStaleProgressAndDismissedBanner(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// Seed a running task that already has a newer 12-01 progress & comment, while its remote description still contains an older 11-27 【进展】.
	oldProg := "【进展】11-27 15:54 Protea · 截图仅含1.0.3样本"
	newProg := "【进展】12-01 17:58 已在群内分享 v1.1.1 性能验证报告"
	desc := "验证新版上线后的接口性能\n" + oldProg
	task := domain.Task{
		ID:             "t-stale-prog",
		Source:         domain.SourceDingTalkDida,
		ExternalID:     "dida-stale-1",
		SourceProjectID: "p1",
		Title:          "验证新版上线后的接口性能",
		Description:    desc,
		Status:         domain.StatusRunning,
		LatestProgress: newProg,
		Comments:       []domain.TaskComment{{ID: "c1", Content: oldProg}, {ID: "c2", Content: newProg}},
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	sy := NewSyncer(st)
	// Remote Dida list_tasks returns the task with oldProg parsed from description -> must NOT clobber newProg or raise SourceChanged!
	_, updated, err := sy.upsertIncoming(ctx, domain.Task{
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "dida-stale-1",
		SourceProjectID: "p1",
		Title:           "验证新版上线后的接口性能",
		Description:     desc,
		LatestProgress:  oldProg,
	})
	if err != nil {
		t.Fatalf("upsertIncomingTask stale: %v", err)
	}
	if updated.SourceChanged {
		t.Fatalf("expected stale 11-27 progress NOT to raise SourceChanged, got msg=%q", updated.SourceUpdateMsg)
	}
	if updated.LatestProgress != newProg {
		t.Fatalf("expected newer LatestProgress preserved, got %q", updated.LatestProgress)
	}

	// Now suppose a genuinely new progress arrives, user dismisses it, and another sync repeats it -> must stay dismissed!
	freshProg := "【进展】12-01 19:30 压测已通过"
	_, updated2, err := sy.upsertIncoming(ctx, domain.Task{
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "dida-stale-1",
		SourceProjectID: "p1",
		Title:           "验证新版上线后的接口性能",
		Description:     desc,
		LatestProgress:  freshProg,
	})
	if err != nil {
		t.Fatalf("upsertIncomingTask fresh: %v", err)
	}
	if !updated2.SourceChanged || !strings.Contains(updated2.SourceUpdateMsg, freshProg) {
		t.Fatalf("expected fresh progress to raise SourceChanged, got %+v", updated2)
	}
	// Simulate DismissSourceUpdate
	_, err = st.UpdateTask(ctx, updated2.ID, func(cur *domain.Task) (bool, error) {
		cur.SourceChanged = false
		cur.SourceUpdateMsg = ""
		cur.DismissedSourceSig = SourceUpdateSignature(*cur)
		return true, nil
	})
	if err != nil {
		t.Fatalf("dismiss UpdateTask: %v", err)
	}
	// Re-sync same freshProg -> must NOT re-raise banner!
	_, updated3, err := sy.upsertIncoming(ctx, domain.Task{
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "dida-stale-1",
		SourceProjectID: "p1",
		Title:           "验证新版上线后的接口性能",
		Description:     desc,
		LatestProgress:  freshProg,
	})
	if err != nil {
		t.Fatalf("upsertIncomingTask after dismiss: %v", err)
	}
	if updated3.SourceChanged {
		t.Fatalf("expected dismissed banner to stay hidden on repeat sync, got msg=%q", updated3.SourceUpdateMsg)
	}
}

func TestIsYunxiaoRecycledOrDeletedErr(t *testing.T) {
	if !isYunxiaoRecycledOrDeletedErr(errors.New("Yunxiao API error (400): 操作失败，当前工作项已进回收站！")) {
		t.Fatalf("expected recycle bin error to be detected")
	}
	if !isYunxiaoRecycledOrDeletedErr(errors.New("work item not found")) {
		t.Fatalf("expected not-found error to be detected")
	}
	if isYunxiaoRecycledOrDeletedErr(errors.New("context deadline exceeded")) {
		t.Fatalf("expected timeout error NOT to be classified as recycled/deleted")
	}
	if got := StripInternalStationTag("【完成】11-30 16:14 依据：已发布（工位：Orca）"); strings.Contains(got, "工位") || got != "【完成】11-30 16:14 依据：已发布" {
		t.Fatalf("expected internal station tag stripped, got %q", got)
	}
	if !isYunxiaoWorkitemDeleted(map[string]any{"logicalStatus": "RECYCLED", "status": map[string]any{"name": "待处理"}}) {
		t.Fatalf("expected logicalStatus=RECYCLED to be detected as deleted")
	}
	if !isYunxiaoWorkitemDeleted(map[string]any{"logicalStatus": "DELETED"}) {
		t.Fatalf("expected logicalStatus=DELETED to be detected as deleted")
	}
	if isYunxiaoWorkitemDeleted(map[string]any{"logicalStatus": "NORMAL", "status": map[string]any{"name": "待处理"}}) {
		t.Fatalf("expected logicalStatus=NORMAL NOT to be detected as deleted")
	}
	parsed := parseYunxiaoWorkitems(`{"workitems":[{"id":"w_live","subject":"正常任务","logicalStatus":"NORMAL","status":{"id":"100005","name":"待处理"}},{"id":"w_rec","subject":"回收站任务","logicalStatus":"RECYCLED","status":{"id":"100005","name":"待处理"}}]}`)
	if len(parsed) != 1 || parsed[0].ID != "w_live" {
		t.Fatalf("expected parseYunxiaoWorkitems to filter RECYCLED workitems, got %+v", parsed)
	}
}

func TestDingTalkContextSelectionPreventsCrossTaskContamination(t *testing.T) {
	ctxMsgs := []DingTalkEventMeta{
		{MsgID: "msgPerf", CID: "cidOona", Sender: "Protea", CreatedAt: "2026-12-02 08:58:00", Text: "[图片消息](mediaId=@lQLPPerfShot) performance，总体看起来没有大问题，有一个成功率有点低了@冯彰显(冯彰显(黄芥子))", IsFileOrMedia: true},
		{MsgID: "msgOther", CID: "cidOona", Sender: "Protea", CreatedAt: "2026-12-02 08:59:00", Text: "@陈念鹏(陈念鹏) 接口是不是还没配置完？"},
		{MsgID: "msgTriv", CID: "cidOona", Sender: "Protea", CreatedAt: "2026-12-02 08:59:30", Text: "都没有"},
		{MsgID: "msgTag", CID: "cidOona", Sender: "Protea", CreatedAt: "2026-12-02 09:00:00", Text: "首页标签那个部分，昨天算法说没做，你这边有处理吗？@冯彰显(冯彰显(黄芥子))"},
	}
	existing := []domain.Task{
		{ID: "dt_perf", DingTalkAnchor: "dingtalk:cidOona:msgPerf", Title: "核查性能监控中偏低的成功率"},
	}
	aliases := []string{"冯彰显", "黄芥子"}

	// 1. AI explicitly returns contextIndices: [] -> MUST keep 上下文 completely empty!
	decEmpty, err := parseDingTalkTriageJSON(`{"action":"create","title":"确认首页标签处理状态","category":"后续跟踪","priority":3,"todoSummary":"核实首页标签状态","contextIndices":[]}`)
	if err != nil || !decEmpty.HasContextSelection || len(decEmpty.ContextIndices) != 0 {
		t.Fatalf("parseDingTalkTriageJSON empty contextIndices failed: dec=%+v err=%v", decEmpty, err)
	}
	sel1 := ResolveSelectedContextMsgs(ctxMsgs[3], decEmpty, ctxMsgs, existing, nil, aliases)
	if len(sel1) != 0 {
		t.Fatalf("expected empty context when AI returned contextIndices=[], got %+v", sel1)
	}

	// 2. Even in offline fallback (HasContextSelection=false), self-contained msgTag must NOT pull unrelated msgPerf / @陈念鹏 / 都没有!
	decNoAI := DingTalkTriageDecision{Action: "create", Title: "确认首页标签处理状态"}
	sel2 := ResolveSelectedContextMsgs(ctxMsgs[3], decNoAI, ctxMsgs, existing, nil, aliases)
	if len(sel2) != 0 {
		t.Fatalf("expected self-contained message fallback to pull 0 unrelated context msgs, got %+v", sel2)
	}

	// 3. Even if AI mistakenly selects a message owned by another task (C1=msgPerf) or @someoneElse (C2=msgOther), guardrails block both!
	decBadAI, err := parseDingTalkTriageJSON(`{"action":"create","title":"测试","contextIndices":["C1","C2"]}`)
	if err != nil {
		t.Fatalf("parseDingTalkTriageJSON failed: %v", err)
	}
	sel3 := ResolveSelectedContextMsgs(ctxMsgs[3], decBadAI, ctxMsgs, existing, nil, aliases)
	if len(sel3) != 0 {
		t.Fatalf("expected occupied-task and @other-only guardrails to block C1/C2, got %+v", sel3)
	}

	// 4. Genuine related context (short referential message + preceding image of the SAME topic) IS preserved!
	sameTopicMsgs := []DingTalkEventMeta{
		{MsgID: "mImg", CID: "cidDM", Sender: "Protea", CreatedAt: "2026-12-02 09:10:00", Text: "[图片消息](mediaId=@lQLPPreview) 是不是可以和这个结合起来？", IsFileOrMedia: true},
		{MsgID: "mAsk", CID: "cidDM", Sender: "Protea", CreatedAt: "2026-12-02 09:10:20", Text: "再加个作品预览，就很方便核对了"},
	}
	decGoodAI, _ := parseDingTalkTriageJSON(`{"action":"create","title":"补充作品预览","contextIndices":["C1"]}`)
	sel4 := ResolveSelectedContextMsgs(sameTopicMsgs[1], decGoodAI, sameTopicMsgs, nil, nil, aliases)
	if len(sel4) != 1 || sel4[0].MsgID != "mImg" {
		t.Fatalf("expected AI-selected related image C1 preserved, got %+v", sel4)
	}
	sel4Fallback := ResolveSelectedContextMsgs(sameTopicMsgs[1], DingTalkTriageDecision{Action: "create"}, sameTopicMsgs, nil, nil, aliases)
	if len(sel4Fallback) != 1 || sel4Fallback[0].MsgID != "mImg" {
		t.Fatalf("expected short referential fallback to preserve related image mImg, got %+v", sel4Fallback)
	}
}

func TestHealDingTalkTasksContextCleansLegacySiblingLeakage(t *testing.T) {
	tasks := []domain.Task{
		{
			ID:             "dt_perf",
			Source:         domain.SourceDingTalkDida,
			DingTalkAnchor: "dingtalk:cidOona:msgPerf",
			Fields: []domain.TaskField{
				{Key: "原话", Value: "[图片消息](mediaId=@lQLPPerfShot)performance，总体看起来没有大问题，前三个看着是新版本的数量也少，有一个成功率有点低了@冯彰显(冯彰显(黄芥子))"},
				{Key: "会话锚点", Value: "dingtalk:cidOona:msgPerf"},
			},
		},
		{
			ID:             "dt_tag",
			Source:         domain.SourceDingTalkDida,
			DingTalkAnchor: "dingtalk:cidOona:msgTag",
			Description:    "钉钉 · 单聊\nProtea · 12-02 09:00\n\n要做\n核实首页标签状态\n\n原话\n首页标签那个部分，昨天算法说没做，你这边有处理吗？@冯彰显(冯彰显(黄芥子))\n\n上下文\nProtea：[图片消息](mediaId=@lQLPPerfShot)performance，总体看起来没有大问题，前三个看着是新版本的数量也少，有一个成功率有点低了@冯彰显(冯彰显(黄芥子))\nProtea：@陈念鹏(陈念鹏) 接口是不是还没配置完？\n\ndingtalk:cidOona:msgTag",
			Fields: []domain.TaskField{
				{Key: "要做", Value: "核实首页标签状态"},
				{Key: "原话", Value: "首页标签那个部分，昨天算法说没做，你这边有处理吗？@冯彰显(冯彰显(黄芥子))"},
				{Key: "上下文", Value: "Protea：[图片消息](mediaId=@lQLPPerfShot)performance，总体看起来没有大问题，前三个看着是新版本的数量也少，有一个成功率有点低了@冯彰显(冯彰显(黄芥子))\nProtea：@陈念鹏(陈念鹏) 接口是不是还没配置完？"},
				{Key: "会话锚点", Value: "dingtalk:cidOona:msgTag"},
			},
			SourceMedia: []domain.SourceMedia{
				{ID: "m1", RemoteID: "@lQLPPerfShot", RemoteMsgID: "msgPerf"},
			},
		},
		{
			ID:             "dt_triv",
			Source:         domain.SourceDingTalkDida,
			DingTalkAnchor: "dingtalk:cidGuan:msgGuan",
			Fields: []domain.TaskField{
				{Key: "原话", Value: "先做好社区看板，用户分层"},
				{Key: "上下文", Value: "关建文：都没有"},
			},
		},
		{
			ID:             "dt_valid",
			Source:         domain.SourceDingTalkDida,
			DingTalkAnchor: "dingtalk:cidProtea:msgPreview",
			Fields: []domain.TaskField{
				{Key: "原话", Value: "再加个作品预览，就很方便核对了"},
				{Key: "上下文", Value: "Protea：[图片消息](mediaId=@lQLPPreview)\nProtea：是不是可以和这个结合起来？"},
			},
		},
	}

	mod := HealDingTalkTasksContext(tasks, []string{"冯彰显", "黄芥子"})
	if len(mod) != 2 {
		t.Fatalf("expected exactly 2 legacy tasks healed (dt_tag, dt_triv), got %v", mod)
	}
	for _, f := range tasks[1].Fields {
		if f.Key == "上下文" {
			t.Fatalf("expected dt_tag contaminated 上下文 to be completely removed, got %q", f.Value)
		}
	}
	if strings.Contains(tasks[1].Description, "performance") || strings.Contains(tasks[1].Description, "陈念鹏") || strings.Contains(tasks[1].Description, "上下文") {
		t.Fatalf("expected dt_tag Description cleaned of polluted 上下文, got:\n%s", tasks[1].Description)
	}
	if !strings.Contains(tasks[1].Description, "dingtalk:cidOona:msgTag") {
		t.Fatalf("expected dt_tag Description to preserve anchor:\n%s", tasks[1].Description)
	}
	if len(tasks[1].SourceMedia) != 0 {
		t.Fatalf("expected sibling-only SourceMedia stripped from dt_tag, got %+v", tasks[1].SourceMedia)
	}
	for _, f := range tasks[2].Fields {
		if f.Key == "上下文" {
			t.Fatalf("expected dt_triv trivial 上下文 removed, got %q", f.Value)
		}
	}
	keptValid := false
	for _, f := range tasks[3].Fields {
		if f.Key == "上下文" && strings.Contains(f.Value, "@lQLPPreview") && strings.Contains(f.Value, "结合起来") {
			keptValid = true
		}
	}
	if !keptValid {
		t.Fatalf("expected genuine related 上下文 on dt_valid preserved, got %+v", tasks[3].Fields)
	}
}

func TestDingTalkGroupMentionsOthersOnlyBlocksCreate(t *testing.T) {
	cfg := domain.DefaultSettings()
	cfg.DingTalkSelfAliases = []string{"冯彰显", "黄芥子"}

	// Exact real message: image token immediately followed by `@李立龙(李立龙)` without space
	msg := DingTalkEventMeta{
		CID:      "cidvUU4qZHezX6rSkJ8fv5T+w==",
		ConvName: "精灵设计开发沟通",
		Sender:   "邵德",
		Text:     "[图片消息](mediaId=@lQDPJwRG4R1FMHHNCfzNBJuwIHB1RNFydecK3wl3FEA7AA)@李立龙(李立龙) 电量和位置没了，是不是设备端没报上去",
	}
	mentions := ExtractDingTalkAtMentions(msg.Text)
	if len(mentions) != 1 || mentions[0] != "李立龙(李立龙)" {
		t.Fatalf("expected only [李立龙(李立龙)] without mediaId leak, got %v", mentions)
	}
	onlyOthers, targets := GroupMentionsOnlyOthers(msg, cfg.DingTalkSelfAliases)
	if !onlyOthers || len(targets) != 1 || targets[0] != "李立龙(李立龙)" {
		t.Fatalf("expected GroupMentionsOnlyOthers=true, got %v %v", onlyOthers, targets)
	}

	// 1. Even if AI erroneously proposes action="create", deterministic guard forces "skip"
	guarded := EnforceDingTalkTriageGuard(
		DingTalkTriageInput{EventKind: "group", Meta: msg, SelfAliases: cfg.DingTalkSelfAliases},
		DingTalkTriageDecision{Action: "create", Title: "排查新版SOS推送丢失电量与位置字段"},
		cfg,
	)
	if guarded.Action != "skip" {
		t.Fatalf("expected group @other-only create to be blocked to skip, got %+v", guarded)
	}

	// 2. Same @other message updating progress on an existing todo is still allowed
	prog := EnforceDingTalkTriageGuard(
		DingTalkTriageInput{EventKind: "group", Meta: msg, SelfAliases: cfg.DingTalkSelfAliases},
		DingTalkTriageDecision{Action: "progress", TargetTaskID: "dt_old", ProgressNote: "【进展】已同步李立龙排查"},
		cfg,
	)
	if prog.Action != "progress" {
		t.Fatalf("expected progress action to pass guard, got %+v", prog)
	}

	// 3. Explicit @me (or co-@me with another person) is allowed to create
	coAtMe := msg
	coAtMe.Text = "@李立龙(李立龙) @冯彰显(冯彰显(黄芥子)) 你们一起查下 SOS 推送"
	okCo := EnforceDingTalkTriageGuard(
		DingTalkTriageInput{EventKind: "group", Meta: coAtMe, SelfAliases: cfg.DingTalkSelfAliases},
		DingTalkTriageDecision{Action: "create", Title: "联合排查SOS推送"},
		cfg,
	)
	if okCo.Action != "create" {
		t.Fatalf("expected co-@me group message to allow create, got %+v", okCo)
	}

	// 4. Ordinary non-watched group message with no @me and no self-alias mention cannot create a new todo
	unaddressed := DingTalkEventMeta{
		CID:      "cidvUU4qZHezX6rSkJ8fv5T+w==",
		ConvName: "精灵设计开发沟通",
		Sender:   "邵德",
		Text:     "设备端蓝牙配网有个偶发超时，硬件那边看下",
	}
	blockedUnaddr := EnforceDingTalkTriageGuard(
		DingTalkTriageInput{EventKind: "group", Meta: unaddressed, SelfAliases: cfg.DingTalkSelfAliases},
		DingTalkTriageDecision{Action: "create", Title: "排查蓝牙配网超时"},
		cfg,
	)
	if blockedUnaddr.Action != "skip" {
		t.Fatalf("expected unaddressed non-watch group create to be blocked to skip, got %+v", blockedUnaddr)
	}
}

func TestYunxiaoReopenedTaskAutoRestoresToInboxAndClearsBatchParent(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "reopen.sqlite"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	// 1. Defect closed inside a batch (`已随批处理流转：已修复`) -> QA reopens to `再次打开` (statusId=30)
	closedInBatch := domain.Task{
		ID:             "tsk_reopen_1",
		Source:         domain.SourceYunxiao,
		ExternalID:     "ext_wtfp_1375",
		Title:          "OONA-后台-通知的from oona里人群编号名单识别仅支持内部ID",
		Status:         domain.StatusDone,
		Phase:          "已随批处理流转：已修复",
		SourceStatus:   "已修复",
		SourceStatusID: "29",
		ParentBatchID:  "batch_4f922256",
		CompletedAt:    &now,
		LastSyncedAt:   &now,
	}
	// 2. Legacy already-flagged reopened task stuck in StatusDone (exact real state of tsk_f57fef49)
	legacyStuck := domain.Task{
		ID:              "tsk_reopen_legacy",
		Source:          domain.SourceYunxiao,
		ExternalID:      "ext_wtfp_legacy",
		Title:           "已标远端重开但滞留已完成",
		Status:          domain.StatusDone,
		Phase:           "已随批处理流转：已修复",
		SourceStatus:    "再次打开",
		SourceStatusID:  "30",
		SourceChanged:   true,
		SourceUpdateMsg: "远端已重新打开（再次打开），可退回待派发重新处理",
		ParentBatchID:   "batch_4f922256",
		CompletedAt:     &now,
		LastSyncedAt:    &now,
	}
	// 3. Task manually closed locally ("仅本地完成") while remote was already `再次打开` (no ParentBatchID, SourceChanged=false) -> must NOT ping-pong back to inbox!
	localOnlyDone := domain.Task{
		ID:             "tsk_local_done",
		Source:         domain.SourceYunxiao,
		ExternalID:     "ext_wtfp_local_done",
		Title:          "仅本地完成的重开缺陷",
		Status:         domain.StatusDone,
		Phase:          "已手动完成",
		SourceStatus:   "再次打开",
		SourceStatusID: "30",
		SourceChanged:  false,
		CompletedAt:    &now,
		LastSyncedAt:   &now,
	}
	for _, tk := range []domain.Task{closedInBatch, legacyStuck, localOnlyDone} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	adapter := &fakeAdapter{
		id:   "yunxiao",
		name: "云效",
		items: []domain.Task{
			{Source: domain.SourceYunxiao, ExternalID: "ext_wtfp_1375", Title: closedInBatch.Title, Status: domain.StatusInbox, SourceStatus: "再次打开", SourceStatusID: "30"},
			{Source: domain.SourceYunxiao, ExternalID: "ext_wtfp_legacy", Title: legacyStuck.Title, Status: domain.StatusInbox, SourceStatus: "再次打开", SourceStatusID: "30"},
			{Source: domain.SourceYunxiao, ExternalID: "ext_wtfp_local_done", Title: localOnlyDone.Title, Status: domain.StatusInbox, SourceStatus: "再次打开", SourceStatusID: "30"},
		},
	}
	syncer := NewSyncer(st, adapter)
	_, newlyAdded := syncer.SyncAllWithNew(ctx, domain.DefaultSettings())

	if len(newlyAdded) != 2 {
		t.Fatalf("expected 2 reopened tasks reported as newlyAdded, got %d: %+v", len(newlyAdded), newlyAdded)
	}

	for _, id := range []string{"tsk_reopen_1", "tsk_reopen_legacy"} {
		got, err := st.GetTask(ctx, id)
		if err != nil || got == nil {
			t.Fatalf("GetTask %s: %v", id, err)
		}
		if got.Status != domain.StatusInbox {
			t.Fatalf("expected %s restored to StatusInbox, got %s", id, got.Status)
		}
		if got.ParentBatchID != "" {
			t.Fatalf("expected %s ParentBatchID cleared so it is visible in inbox, got %q", id, got.ParentBatchID)
		}
		if got.CompletedAt != nil {
			t.Fatalf("expected %s CompletedAt cleared, got %v", id, got.CompletedAt)
		}
		if !got.SourceChanged || !strings.Contains(got.SourceUpdateMsg, "重新收入待派发") {
			t.Fatalf("expected %s reopen banner, got changed=%v msg=%q", id, got.SourceChanged, got.SourceUpdateMsg)
		}
	}

	gotLocal, _ := st.GetTask(ctx, "tsk_local_done")
	if gotLocal == nil || gotLocal.Status != domain.StatusDone {
		t.Fatalf("expected local-only done task to stay StatusDone without ping-pong, got %+v", gotLocal)
	}
}

type inspectingFakeAdapter struct {
	fakeAdapter
	inspections map[string]RemoteTaskInspection
}

func (f *inspectingFakeAdapter) InspectMissingTask(_ context.Context, _ domain.AppSettings, task domain.Task) RemoteTaskInspection {
	if info, ok := f.inspections[task.ExternalID]; ok {
		return info
	}
	return RemoteTaskInspection{Kind: RemoteStateUnknown}
}

func TestSyncerVerifiedMissingTaskInspection(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()
	now := time.Now().UTC()

	seed := []domain.Task{
		// 1. Active review task with legacy vague banner -> verified as 已修复 -> self-heals to exact status & message!
		{ID: "t_fixed", Source: domain.SourceYunxiao, ExternalID: "ext_fixed", Title: "已修复任务", Status: domain.StatusReview, SourceStatus: "closed_at_source", SourceChanged: true, SourceUpdateMsg: "来源侧已完成或已删除，可自行决定中止、撤回还是继续", CreatedAt: now, UpdatedAt: now},
		// 2. Running task deleted remotely -> exact deleted message
		{ID: "t_deleted", Source: domain.SourceYunxiao, ExternalID: "ext_deleted", Title: "被删任务", Status: domain.StatusRunning, SourceStatus: "处理中", CreatedAt: now, UpdatedAt: now},
		// 3. Running task reassigned to 李四 -> exact reassigned message + updated assignee
		{ID: "t_reassigned", Source: domain.SourceYunxiao, ExternalID: "ext_reassigned", Title: "转派任务", Status: domain.StatusRunning, SourceStatus: "处理中", SourceAssignee: "张三", CreatedAt: now, UpdatedAt: now},
		// 4. Review task still open remotely (transient search miss) -> self-heals & clears legacy false banner!
		{ID: "t_transient_open", Source: domain.SourceYunxiao, ExternalID: "ext_open", Title: "瞬时漏拉任务", Status: domain.StatusReview, SourceStatus: "closed_at_source", SourceChanged: true, SourceUpdateMsg: "来源侧已完成或已删除，可自行决定中止、撤回还是继续", CreatedAt: now, UpdatedAt: now},
		// 5. Running task with network error during inspect -> stays quiet (NEVER emits vague banner!)
		{ID: "t_unknown_err", Source: domain.SourceYunxiao, ExternalID: "ext_unknown", Title: "网络超时任务", Status: domain.StatusRunning, SourceStatus: "处理中", CreatedAt: now, UpdatedAt: now},
		// 6. Inbox task verified as reassigned -> archived with exact reason
		{ID: "t_inbox_reassigned", Source: domain.SourceYunxiao, ExternalID: "ext_inbox_reassigned", Title: "待办转派", Status: domain.StatusInbox, SourceStatus: "待处理", CreatedAt: now, UpdatedAt: now},
		// 7. Active batch + merged archived Yunxiao subtask -> sync must still update subtask's SourceStatus from 处理中 -> 已修复!
		{ID: "batch_active_1", Source: domain.SourceLocal, ExternalID: "batch_active_1", Title: "批处理测试", Status: domain.StatusReview, Subtasks: []domain.BatchSubtask{{TaskID: "t_batch_sub_1", Title: "批处理子缺陷", SourceLbl: "云效 · WTFP-1457"}}, CreatedAt: now, UpdatedAt: now},
		{ID: "t_batch_sub_1", Source: domain.SourceYunxiao, ExternalID: "ext_batch_sub_fixed", Title: "批处理子缺陷", Status: domain.StatusArchived, ParentBatchID: "batch_active_1", SourceStatus: "处理中", SourceStatusID: "100010", CreatedAt: now, UpdatedAt: now},
	}
	for _, tk := range seed {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	ad := &inspectingFakeAdapter{
		fakeAdapter: fakeAdapter{id: "yunxiao", name: "云效工作项", items: nil},
		inspections: map[string]RemoteTaskInspection{
			"ext_fixed":            {Kind: RemoteStateCompleted, StatusID: "29", StatusName: "已修复"},
			"ext_deleted":          {Kind: RemoteStateDeleted, StatusID: "deleted", StatusName: "已删除"},
			"ext_reassigned":       {Kind: RemoteStateReassigned, StatusID: "28", StatusName: "处理中", Assignee: "李四", AssigneeID: "u_lisi"},
			"ext_open":             {Kind: RemoteStateOpen, StatusID: "28", StatusName: "处理中"},
			"ext_unknown":          {Kind: RemoteStateUnknown},
			"ext_inbox_reassigned": {Kind: RemoteStateReassigned, StatusID: "28", StatusName: "处理中", Assignee: "王五"},
			"ext_batch_sub_fixed":  {Kind: RemoteStateCompleted, StatusID: "29", StatusName: "已修复"},
		},
	}
	syncer := NewSyncer(st, ad)
	syncer.SyncAll(ctx, domain.DefaultSettings())

	gFixed, _ := st.GetTask(ctx, "t_fixed")
	if gFixed.SourceStatus != "已修复" || !strings.Contains(gFixed.SourceUpdateMsg, "已变更为「已修复」") || strings.Contains(gFixed.SourceUpdateMsg, "已完成或已删除") {
		t.Fatalf("expected exact 已修复 message, got status=%q msg=%q", gFixed.SourceStatus, gFixed.SourceUpdateMsg)
	}
	if len(gFixed.SourceEvents) != 1 || gFixed.SourceEvents[0].Kind != "completed" || gFixed.SourceEvents[0].StatusName != "已修复" || gFixed.SourceEvents[0].Dismissed {
		t.Fatalf("expected recorded active completed SourceEvent, got %+v", gFixed.SourceEvents)
	}
	gDel, _ := st.GetTask(ctx, "t_deleted")
	if gDel.SourceStatus != "已删除" || !strings.Contains(gDel.SourceUpdateMsg, "已删除该任务") {
		t.Fatalf("expected exact deleted message, got status=%q msg=%q", gDel.SourceStatus, gDel.SourceUpdateMsg)
	}
	if len(gDel.SourceEvents) != 1 || gDel.SourceEvents[0].Kind != "deleted" {
		t.Fatalf("expected recorded deleted SourceEvent, got %+v", gDel.SourceEvents)
	}
	gRe, _ := st.GetTask(ctx, "t_reassigned")
	if gRe.SourceAssignee != "李四" || !strings.Contains(gRe.SourceUpdateMsg, "已转派给「李四」") {
		t.Fatalf("expected exact reassigned message, got assignee=%q msg=%q", gRe.SourceAssignee, gRe.SourceUpdateMsg)
	}
	if len(gRe.SourceEvents) != 1 || gRe.SourceEvents[0].Kind != "reassigned" || gRe.SourceEvents[0].Assignee != "李四" {
		t.Fatalf("expected recorded reassigned SourceEvent, got %+v", gRe.SourceEvents)
	}
	gOpen, _ := st.GetTask(ctx, "t_transient_open")
	if gOpen.SourceChanged || gOpen.SourceStatus != "处理中" || gOpen.SourceUpdateMsg != "" || len(gOpen.SourceEvents) != 0 {
		t.Fatalf("expected transient open miss to clear legacy false banner without events, got changed=%v status=%q msg=%q events=%+v", gOpen.SourceChanged, gOpen.SourceStatus, gOpen.SourceUpdateMsg, gOpen.SourceEvents)
	}
	gUnk, _ := st.GetTask(ctx, "t_unknown_err")
	if gUnk.SourceChanged || gUnk.SourceUpdateMsg != "" || len(gUnk.SourceEvents) != 0 {
		t.Fatalf("expected unknown network error to stay quiet without vague guess, got changed=%v msg=%q events=%+v", gUnk.SourceChanged, gUnk.SourceUpdateMsg, gUnk.SourceEvents)
	}
	gInbox, _ := st.GetTask(ctx, "t_inbox_reassigned")
	if gInbox.Status != domain.StatusArchived || !strings.Contains(gInbox.SourceUpdateMsg, "已转派给「王五」") || len(gInbox.SourceEvents) != 1 {
		t.Fatalf("expected inbox reassigned archived with exact reason and history event, got status=%s msg=%q events=%+v", gInbox.Status, gInbox.SourceUpdateMsg, gInbox.SourceEvents)
	}
	gBatchSub, _ := st.GetTask(ctx, "t_batch_sub_1")
	if gBatchSub.Status != domain.StatusArchived || gBatchSub.ParentBatchID != "batch_active_1" || gBatchSub.SourceStatus != "已修复" || gBatchSub.SourceStatusID != "29" {
		t.Fatalf("expected active batch subtask to refresh SourceStatus to 已修复 while staying in batch, got st=%s parent=%q srcSt=%q srcStId=%q", gBatchSub.Status, gBatchSub.ParentBatchID, gBatchSub.SourceStatus, gBatchSub.SourceStatusID)
	}
}

func TestDidaDateParsingAlignStartWithDueAndUpdateRemoteTask(t *testing.T) {
	// 1. Short display formats ("今日 23:59", "明日 18:00", "12-03 23:59", "12-05", "2026-12-05") must all parse cleanly.
	if iso, allDay, ok := parseDidaDateInput("今日 18:30"); !ok || allDay || !strings.Contains(iso, "T18:30:00") {
		t.Fatalf("parseDidaDateInput(今日 18:30) = (%q, allDay=%v, ok=%v)", iso, allDay, ok)
	}
	if iso, allDay, ok := parseDidaDateInput("12-03 23:59"); !ok || allDay || !strings.Contains(iso, "-12-03T23:59:00") {
		t.Fatalf("parseDidaDateInput(12-03 23:59) = (%q, allDay=%v, ok=%v)", iso, allDay, ok)
	}
	if iso, allDay, ok := parseDidaDateInput("2026-12-05"); !ok || !allDay || !strings.HasPrefix(iso, "2026-12-05T00:00:00") {
		t.Fatalf("parseDidaDateInput(2026-12-05) = (%q, allDay=%v, ok=%v)", iso, allDay, ok)
	}

	// 2. AlignDidaStartWithDue must move startAt together when due changes on single-point or same-day tasks.
	if got := AlignDidaStartWithDue("12-03 23:59", "12-03 23:59", "12-03 23:59", "2026-12-04 23:59"); got != "2026-12-04 23:59" {
		t.Fatalf("expected single-point task startAt to align with new due, got %q", got)
	}
	if got := AlignDidaStartWithDue("12-03 10:00", "12-03 18:00", "12-03 10:00", "2026-12-05 18:00"); got != "2026-12-05 10:00" {
		t.Fatalf("expected same-day window startAt to shift onto new due day preserving 10:00, got %q", got)
	}
	if got := AlignDidaStartWithDue("12-03 23:59", "12-03 23:59", "12-03 23:59", ""); got != "" {
		t.Fatalf("expected clearing due on single-point task to also clear startAt, got %q", got)
	}
	// Explicit user change to startAt must be preserved untouched.
	if got := AlignDidaStartWithDue("12-03 10:00", "12-03 18:00", "2026-12-04 09:00", "2026-12-06 18:00"); got != "2026-12-04 09:00" {
		t.Fatalf("expected explicit startAt edit to be preserved, got %q", got)
	}

	// 3. Verify DidaAdapter.UpdateRemoteTask sends startDate + dueDate + isAllDay + timeZone, and explicit null when clearing!
	var captured []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		if method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{"protocolVersion": "2025-03-26"}})
			return
		}
		if method == "tools/call" {
			params, _ := rpc["params"].(map[string]any)
			args, _ := params["arguments"].(map[string]any)
			if taskMap, ok := args["task"].(map[string]any); ok {
				captured = append(captured, taskMap)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": `{"id":"ext_1"}`}}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{}})
	}))
	defer srv.Close()

	adapter := &DidaAdapter{}
	cfg := domain.DefaultSettings()
	cfg.DidaEndpoint = srv.URL

	// Case A: Rescheduled timed task (both startAt and dueAt set)
	err := adapter.UpdateRemoteTask(context.Background(), cfg, domain.Task{
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "ext_1",
		SourceProjectID: "proj_1",
		Title:           "测试待办",
		StartAt:         "2026-12-04 23:59",
		DueAt:           "2026-12-04 23:59",
	})
	if err != nil {
		t.Fatalf("UpdateRemoteTask timed: %v", err)
	}
	// Case B: Date-only task with empty startAt -> mirrors startDate and sets isAllDay=true
	err = adapter.UpdateRemoteTask(context.Background(), cfg, domain.Task{
		Source:          domain.SourceDida,
		ExternalID:      "ext_1",
		SourceProjectID: "proj_1",
		Title:           "测试全天待办",
		StartAt:         "",
		DueAt:           "2026-12-05",
	})
	if err != nil {
		t.Fatalf("UpdateRemoteTask all-day: %v", err)
	}
	// Case C: Cleared dates -> sends explicit null for both startDate and dueDate
	err = adapter.UpdateRemoteTask(context.Background(), cfg, domain.Task{
		Source:          domain.SourceDida,
		ExternalID:      "ext_1",
		SourceProjectID: "proj_1",
		Title:           "测试清除时间",
		StartAt:         "",
		DueAt:           "",
	})
	if err != nil {
		t.Fatalf("UpdateRemoteTask clear: %v", err)
	}

	if len(captured) != 3 {
		t.Fatalf("expected 3 update_task calls, got %d", len(captured))
	}
	c0 := captured[0]
	if !strings.HasPrefix(strAny(c0["startDate"]), "2026-12-04T23:59:00") || !strings.HasPrefix(strAny(c0["dueDate"]), "2026-12-04T23:59:00") || c0["isAllDay"] != false || c0["timeZone"] != "Asia/Shanghai" {
		t.Fatalf("unexpected timed update payload: %+v", c0)
	}
	c1 := captured[1]
	if !strings.HasPrefix(strAny(c1["startDate"]), "2026-12-05T00:00:00") || !strings.HasPrefix(strAny(c1["dueDate"]), "2026-12-05T00:00:00") || c1["isAllDay"] != true {
		t.Fatalf("unexpected all-day update payload: %+v", c1)
	}
	c2 := captured[2]
	if v, exists := c2["dueDate"]; !exists || v != nil {
		t.Fatalf("expected explicit dueDate: null when cleared, got exists=%v val=%#v", exists, v)
	}
	if v, exists := c2["startDate"]; !exists || v != nil {
		t.Fatalf("expected explicit startDate: null when cleared, got exists=%v val=%#v", exists, v)
	}
}

func TestDescribeSourceMetaDiffExplicitAndNoFalseAlarms(t *testing.T) {
	todayYMD := time.Now().Local().Format("2006-01-02")
	// 1. Equivalent date display ("YYYY-MM-DD 23:59" vs "今日 23:59") & CRLF noise must NOT raise a false update banner!
	if diff := describeSourceMetaDiff("验证时区", "验证时区", todayYMD+" 23:59", "今日 23:59", "第一行\r\n第二行  ", "第一行\n第二行"); diff != "" {
		t.Fatalf("expected cosmetic date/CRLF normalization to produce empty diff, got %q", diff)
	}
	// 2. Real due-date change states exact old -> new transition.
	if diff := describeSourceMetaDiff("验证时区", "验证时区", "今日 23:59", "12-06 18:00", "内容", "内容"); !strings.Contains(diff, "截止时间：今日 23:59 → 12-06 18:00") {
		t.Fatalf("expected explicit due diff, got %q", diff)
	}
	// 3. Real description addition extracts exact added line instead of generic "标题/描述或截止时间已更新".
	if diff := describeSourceMetaDiff("旧标题", "新标题", "12-04 23:59", "12-04 23:59", "原需求内容", "原需求内容\n补充：需要同时检查 apigw 日志时区"); !strings.Contains(diff, "标题变更为「新标题」（原「旧标题」）") || !strings.Contains(diff, "描述新增：「补充：需要同时检查 apigw 日志时区」") {
		t.Fatalf("expected explicit title + description diff, got %q", diff)
	}
	// 4. Cross-midnight rollover ("今日 23:59" on Dec 4 -> "12-04 23:59" on Dec 5, and bare "今日" -> "12-04") must NOT raise a false banner!
	day1 := time.Date(2026, 12, 4, 22, 0, 0, 0, time.Local)
	day2 := time.Date(2026, 12, 5, 8, 50, 0, 0, time.Local)
	if diff := describeSourceMetaDiffAt("验证时区", "验证时区", "今日 23:59", "12-04 23:59", "内容", "内容", day1, day2); diff != "" {
		t.Fatalf("expected cross-midnight '今日 23:59' -> '12-04 23:59' to be silent, got %q", diff)
	}
	if diff := describeSourceMetaDiffAt("验证时区", "验证时区", "今日", "12-04", "内容", "内容", day1, day2); diff != "" {
		t.Fatalf("expected cross-midnight bare '今日' -> '12-04' to be silent, got %q", diff)
	}
	if diff := describeSourceMetaDiffAt("验证时区", "验证时区", "明日 18:00", "今日 18:00", "内容", "内容", day1, day2); diff != "" {
		t.Fatalf("expected cross-midnight '明日 18:00' -> '今日 18:00' to be silent, got %q", diff)
	}
	// 5. Real cross-midnight reschedule ("今日 23:59" on Dec 4 -> "今日 23:59" on Dec 5) DOES notify with resolved old date!
	if diff := describeSourceMetaDiffAt("验证时区", "验证时区", "今日 23:59", "今日 23:59", "内容", "内容", day1, day2); diff != "截止时间：12-04 23:59 → 今日 23:59" {
		t.Fatalf("expected real reschedule across midnight to show resolved date, got %q", diff)
	}
	// 6. Previously persisted cross-midnight bogus notice self-heals on next sync.
	staleTask := domain.Task{
		DueAt:           "12-04 23:59",
		CreatedAt:       day1,
		SourceChanged:   true,
		SourceUpdateMsg: "截止时间：今日 23:59 → 12-04 23:59，可一键同步给当前智能体",
	}
	if !isStaleCrossMidnightDueNotice(staleTask.SourceUpdateMsg, staleTask, day2) {
		t.Fatalf("expected stale cross-midnight notice to be detected for auto-clear")
	}
	realTask := domain.Task{
		DueAt:           "12-06 18:00",
		CreatedAt:       day1,
		SourceChanged:   true,
		SourceUpdateMsg: "截止时间：今日 23:59 → 12-06 18:00，可一键同步给当前智能体",
	}
	if isStaleCrossMidnightDueNotice(realTask.SourceUpdateMsg, realTask, day2) {
		t.Fatalf("expected real due-date change notice NOT to be cleared")
	}
}

func TestSyncerReopenClearsWritebackLedgerForSecondWriteback(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	adapter := &fakeAdapter{
		id:   "dida365",
		name: "滴答清单",
		items: []domain.Task{{
			Source:          domain.SourceDida,
			ExternalID:      "dida_reopen_1",
			SourceProjectID: "proj_1",
			Title:           "重开任务二次回写测试",
			SourceStatus:    "未完成",
			SourceStatusID:  "undone",
		}},
	}
	syncer := NewSyncer(st, adapter)
	cfg := domain.DefaultSettings()
	ctx := context.Background()

	// 1. Initial sync pulls open task
	syncer.SyncAll(ctx, cfg)
	t1, _ := st.FindByExternalID(ctx, domain.SourceDida, "dida_reopen_1")
	if t1 == nil {
		t.Fatal("expected synced task")
	}

	// 2. Complete & writeback #1 -> adapter.wbCount == 1
	if _, err := syncer.Writeback(ctx, cfg, *t1, "第一次完成"); err != nil {
		t.Fatalf("first writeback: %v", err)
	}
	if adapter.wbCount != 1 {
		t.Fatalf("expected 1 writeback call, got %d", adapter.wbCount)
	}
	_, _ = st.UpdateTask(ctx, t1.ID, func(cur *domain.Task) (bool, error) {
		cur.Status = domain.StatusDone
		cur.SourceStatus = "已完成"
		cur.SourceStatusID = "completed"
		cur.WritebackStatus = domain.WritebackSucceeded
		cur.WritebackKey = string(cur.Source) + ":" + cur.ExternalID + ":" + cur.ID
		return true, nil
	})

	// 3. Remote reopens task -> SyncAll returns it to StatusInbox AND clears writeback_ledger!
	syncer.SyncAll(ctx, cfg)
	reopened, _ := st.GetTask(ctx, t1.ID)
	if reopened == nil || reopened.Status != domain.StatusInbox || reopened.WritebackKey != "" {
		t.Fatalf("expected reopened inbox task with cleared writeback key, got %+v", reopened)
	}

	// 4. Complete & writeback #2 -> MUST actually invoke adapter again (wbCount == 2, never silently skipped)!
	if _, err := syncer.Writeback(ctx, cfg, *reopened, "第二次完成"); err != nil {
		t.Fatalf("second writeback after reopen: %v", err)
	}
	if adapter.wbCount != 2 {
		t.Fatalf("expected 2nd writeback call after remote reopen, got %d", adapter.wbCount)
	}
}

func TestDidaUpdateRemoteTaskCallsCompleteTaskOnCompleted(t *testing.T) {
	var calledTools []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		method, _ := req["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		if method == "initialize" {
			w.Header().Set("Mcp-Session-Id", "sess-complete-1")
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`))
			return
		}
		if method == "tools/call" {
			params, _ := req["params"].(map[string]any)
			name, _ := params["name"].(string)
			calledTools = append(calledTools, name)
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"{\"ok\":true}"}]}}`))
	}))
	defer srv.Close()

	cfg := domain.DefaultSettings()
	cfg.DidaEndpoint = srv.URL
	cfg.DidaToken = "tok"
	adapter := &DidaAdapter{}
	err := adapter.UpdateRemoteTask(context.Background(), cfg, domain.Task{
		Source:          domain.SourceDida,
		ExternalID:      "ext_done_1",
		SourceProjectID: "proj_done_1",
		Title:           "通过状态编辑完成滴答任务",
		SourceStatusID:  "completed",
		SourceStatus:    "已完成",
	})
	if err != nil {
		t.Fatalf("UpdateRemoteTask completed: %v", err)
	}
	if len(calledTools) != 2 || calledTools[0] != "update_task" || calledTools[1] != "complete_task" {
		t.Fatalf("expected [update_task complete_task], got %v", calledTools)
	}
}

func TestYunxiaoWrappedPayloadsAndReassignedColleagueSubtaskImport(t *testing.T) {
	// 1. decodeJSONObjects unwraps both nested arrays (camelCase workItemTypes) and single-object wrappers (workitem/data)
	singleWrapped := decodeJSONObjects(`{"workitem":{"id":"wi-123","serialNumber":"WTFP-999","subject":"Wrapped"}}`, "workitem", "data", "result")
	if len(singleWrapped) != 1 || singleWrapped[0]["id"] != "wi-123" {
		t.Fatalf("expected single-object wrapper unwrapped, got %+v", singleWrapped)
	}
	nestedArr := decodeJSONObjects(`{"data":{"workItemTypes":[{"id":"wt-task","name":"任务","categoryId":"Task"}]}}`, "workitemTypes", "workItemTypes", "items", "data")
	if len(nestedArr) != 1 || nestedArr[0]["id"] != "wt-task" {
		t.Fatalf("expected nested camelCase workItemTypes unwrapped, got %+v", nestedArr)
	}

	// 2. Colleague-assigned split subtask later reassigned to ME MUST import locally and bind Parent.SplitChildren.LocalTaskID!
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	parent := domain.Task{
		ID:         "tsk_parent_reassign",
		Source:     domain.SourceYunxiao,
		ExternalID: "yx-parent-1",
		Title:      "原需求：评论审核",
		Status:     domain.StatusInbox,
		SplitChildren: []domain.SplitChildRecord{
			{
				ID:            "sc_colleague_1",
				Title:         "APP 端接入评论审核",
				Role:          "app",
				RoleLabel:     "APP开发",
				OwnerScope:    "other",
				AssigneeID:    "u_colleague",
				AssigneeName:  "张APP",
				YunxiaoID:     "yx-child-colleague-1",
				YunxiaoSerial: "WTFP-888",
				LocalTaskID:   "", // originally colleague-only!
			},
		},
	}
	if err := st.SaveTask(ctx, parent); err != nil {
		t.Fatalf("SaveTask parent: %v", err)
	}

	// Mock Yunxiao adapter returning the subtask NOW assigned to ME (SourceAssigneeID == "u_me")
	fakeYX := &fakeAdapter{
		id:   "yunxiao",
		name: "云效",
		items: []domain.Task{
			{
				Source:           domain.SourceYunxiao,
				ExternalID:       "yx-child-colleague-1",
				SourceProjectID:  "proj-1",
				Title:            "APP 端接入评论审核",
				SourceAssigneeID: "u_me",
				SourceAssignee:   "我自己",
				SourceStatus:     "开发中",
			},
		},
	}
	sy := NewSyncer(st, fakeYX)
	// Seed cached currentYXUserID via SyncAll or direct field test:
	cfg := domain.DefaultSettings()
	// Because fakeAdapter isn't *YunxiaoAdapter, verify colleague non-reassignment vs reassignment via explicit CurrentUserID check:
	// First verify colleague-owned item with different assignee is NOT imported into local inbox
	fakeYX.items[0].SourceAssigneeID = "u_colleague"
	fakeYX.items[0].SourceAssignee = "张APP"
	sy.SyncAll(ctx, cfg)
	if found, _ := st.FindByExternalID(ctx, domain.SourceYunxiao, "yx-child-colleague-1"); found != nil {
		t.Fatalf("colleague-only split child must NOT be imported into local inbox, got %+v", found)
	}
	reloadedPar, _ := st.GetTask(ctx, parent.ID)
	if reloadedPar == nil || len(reloadedPar.SplitChildren) != 1 || reloadedPar.SplitChildren[0].YunxiaoStatus != "开发中" {
		t.Fatalf("expected colleague split child YunxiaoStatus synced in place, got %+v", reloadedPar)
	}

	// 3. Self-owned split child (LocalTaskID != "") sync MUST also backfill YunxiaoSerial + status onto parent.SplitChildren!
	parentSelf := domain.Task{
		ID:         "tsk_parent_self_sync",
		Source:     domain.SourceYunxiao,
		ExternalID: "yx-parent-self",
		Title:      "原需求：自研同步回填",
		Status:     domain.StatusInbox,
		SplitChildren: []domain.SplitChildRecord{
			{ID: "sc_self_1", Title: "后端自研", Role: "backend_self", OwnerScope: "self", YunxiaoID: "yx-child-self-1", YunxiaoSerial: "", YunxiaoStatus: "待处理", LocalTaskID: "tsk_local_self_1"},
		},
	}
	if err := st.SaveTask(ctx, parentSelf); err != nil {
		t.Fatal(err)
	}
	fakeYX.items = append(fakeYX.items, domain.Task{
		Source:          domain.SourceYunxiao,
		ExternalID:      "yx-child-self-1",
		SourceProjectID: "proj-1",
		SourceLabel:     "云效 · WTFP-1559",
		Title:           "后端自研",
		SourceStatus:    "测试中",
	})
	sy.SyncAll(ctx, cfg)
	reloadedSelfPar, _ := st.GetTask(ctx, parentSelf.ID)
	if reloadedSelfPar == nil || len(reloadedSelfPar.SplitChildren) != 1 || reloadedSelfPar.SplitChildren[0].YunxiaoSerial != "WTFP-1559" || reloadedSelfPar.SplitChildren[0].YunxiaoStatus != "测试中" {
		t.Fatalf("expected self split child YunxiaoSerial=WTFP-1559 & YunxiaoStatus=测试中 backfilled onto parent, got %+v", reloadedSelfPar.SplitChildren)
	}

	// 4. extractYunxiaoSerialFromLabel rejects dates/Chinese tokens and handles hyphenated project keys
	if got := extractYunxiaoSerialFromLabel("云效 · 2026-12"); got != "" {
		t.Fatalf("expected date 2026-12 rejected, got %q", got)
	}
	if got := extractYunxiaoSerialFromLabel("云效 · 需求-123"); got != "" {
		t.Fatalf("expected Chinese prefix rejected, got %q", got)
	}
	if got := extractYunxiaoSerialFromLabel("云效 · MY-PROJ-456"); got != "MY-PROJ-456" {
		t.Fatalf("expected hyphenated project key MY-PROJ-456 extracted, got %q", got)
	}
}

func TestUpsertIncomingSkipsDeletedExternalTombstone(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "tombstone_sync.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	syncer := NewSyncer(st)
	inc := domain.Task{
		Source:     domain.SourceYunxiao,
		ExternalID: "yx_del_test_1",
		Title:      "误拉取的工作项",
		Status:     domain.StatusInbox,
	}
	isNew, created, err := syncer.upsertIncoming(ctx, inc)
	if err != nil || !isNew || created.ID == "" {
		t.Fatalf("initial upsertIncoming failed: isNew=%v created=%+v err=%v", isNew, created, err)
	}
	if _, _, err := st.DeleteTask(ctx, created.ID, true, nil); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	isNewAgain, _, err := syncer.upsertIncoming(ctx, inc)
	if err != nil {
		t.Fatalf("second upsertIncoming err: %v", err)
	}
	if isNewAgain {
		t.Fatalf("expected deleted external task NOT to be resurrected by sync")
	}
	if found, _ := st.FindByExternalID(ctx, domain.SourceYunxiao, "yx_del_test_1"); found != nil {
		t.Fatalf("expected tombstoned task absent from store, got %+v", found)
	}

	// Cross-source tombstone: deleting a dingtalk_dida task synced to Dida365 must also block dida365 re-import
	dtInc := domain.Task{
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "dida_shared_ext_1",
		SourceProjectID: "proj_1",
		Title:           "钉钉转滴答任务",
		Status:          domain.StatusInbox,
	}
	isNewDt, createdDt, err := syncer.upsertIncoming(ctx, dtInc)
	if err != nil || !isNewDt {
		t.Fatalf("upsert dingtalk_dida failed: isNew=%v err=%v", isNewDt, err)
	}
	if _, _, err := st.DeleteTask(ctx, createdDt.ID, true, nil); err != nil {
		t.Fatalf("DeleteTask(dingtalk_dida): %v", err)
	}
	didaMirror := domain.Task{
		Source:          domain.SourceDida,
		ExternalID:      "dida_shared_ext_1",
		SourceProjectID: "proj_1",
		Title:           "钉钉转滴答任务",
		Status:          domain.StatusInbox,
	}
	isNewMirror, _, err := syncer.upsertIncoming(ctx, didaMirror)
	if err != nil {
		t.Fatalf("upsert dida365 mirror err: %v", err)
	}
	if isNewMirror {
		t.Fatalf("expected deleted dingtalk_dida task NOT to be resurrected as dida365")
	}
}

func TestYunxiaoOfficialMCPDirectAndPrefixAdaptation(t *testing.T) {
	ctx := context.Background()

	// 1. Official hosted endpoint resolution & unconfigured guard
	cfgEmpty := domain.DefaultSettings()
	cfgEmpty.YunxiaoEndpoint = domain.OfficialYunxiaoMCPEndpoint
	if IsSourceConfigured(cfgEmpty, "yunxiao") {
		t.Fatalf("expected official Yunxiao endpoint with empty token to report unconfigured")
	}
	cfgTokenOnly := domain.DefaultSettings()
	cfgTokenOnly.YunxiaoToken = "pt-test-token-123"
	if got := resolveYunxiaoEndpoint(cfgTokenOnly); got != domain.OfficialYunxiaoMCPEndpoint {
		t.Fatalf("expected token-only config to resolve to OfficialYunxiaoMCPEndpoint, got %q", got)
	}
	if !IsSourceConfigured(cfgTokenOnly, "yunxiao") {
		t.Fatalf("expected token-only Yunxiao config to report configured")
	}

	// 2. Direct / official hosted MCP server: expects unprefixed tool name + Authorization/X-Yunxiao-Token headers
	var gotAuth, gotYxHdr, gotTool string
	srvDirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-direct-1")
		if req.Method == "initialize" {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`))
			return
		}
		gotAuth = r.Header.Get("Authorization")
		gotYxHdr = r.Header.Get("X-Yunxiao-Token")
		gotTool = strAny(req.Params["name"])
		if gotTool != "get_current_organization_info" {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"error":{"code":-32601,"message":"Tool not found"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"{\"lastOrganization\":\"org_direct_1\"}"}]}}`))
	}))
	defer srvDirect.Close()

	cliDirect := newYunxiaoMCPClient(srvDirect.URL, "pt-test-token-123", 5*time.Second)
	raw, err := cliDirect.CallTool(ctx, "yunxiao__get_current_organization_info", map[string]any{})
	if err != nil {
		t.Fatalf("direct unprefixed CallTool failed: %v", err)
	}
	if gotAuth != "Bearer pt-test-token-123" || gotYxHdr != "pt-test-token-123" || gotTool != "get_current_organization_info" {
		t.Fatalf("unexpected direct request: auth=%q yxHdr=%q tool=%q", gotAuth, gotYxHdr, gotTool)
	}
	if !strings.Contains(raw, "org_direct_1") {
		t.Fatalf("unexpected response payload: %q", raw)
	}

	// 3. Custom gateway (non-/magpie/ URL) that still requires yunxiao__ prefix -> automatic fallback & caching!
	var calls []string
	srvPrefixed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     any            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-pref-1")
		if req.Method == "initialize" {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`))
			return
		}
		name := strAny(req.Params["name"])
		calls = append(calls, name)
		if name != "yunxiao__get_current_organization_info" {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"error":{"code":-32601,"message":"Unknown tool"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"{\"lastOrganization\":\"org_pref_1\"}"}]}}`))
	}))
	defer srvPrefixed.Close()

	cliPref := newYunxiaoMCPClient(srvPrefixed.URL, "", 5*time.Second)
	raw2, err := cliPref.CallTool(ctx, "yunxiao__get_current_organization_info", map[string]any{})
	if err != nil || !strings.Contains(raw2, "org_pref_1") {
		t.Fatalf("prefixed fallback CallTool failed: raw=%q err=%v", raw2, err)
	}
	// Second call must hit prefixed name immediately (cached per endpoint)
	raw3, err := cliPref.CallTool(ctx, "yunxiao__get_current_organization_info", map[string]any{})
	if err != nil || !strings.Contains(raw3, "org_pref_1") {
		t.Fatalf("second prefixed CallTool failed: raw=%q err=%v", raw3, err)
	}
	if len(calls) != 3 || calls[0] != "get_current_organization_info" || calls[1] != "yunxiao__get_current_organization_info" || calls[2] != "yunxiao__get_current_organization_info" {
		t.Fatalf("expected [unprefixed, prefixed, cached-prefixed] calls, got %+v", calls)
	}
}

func TestSyncReassignedBackRestoresManuallyArchivedTask(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	// Reproduce WTFP-1537: user ran it on Orca (phase="待验收"), AI reassigned to 陈念鹏,
	// user manually archived it (ManuallyArchived=true), and later 陈念鹏 reassigned it BACK to 冯彰显.
	// Even if a prior sync had already overwritten SourceAssignee="冯彰显" while leaving the old
	// "已转派给「陈念鹏」" notice & archived status, the next sync must auto-restore it cleanly!
	seed := []domain.Task{
		{
			ID:               "t_reassigned_back",
			Source:           domain.SourceYunxiao,
			ExternalID:       "ext_1537",
			Title:            "V1.2正式版-一直无法保存及发布作品",
			Status:           domain.StatusArchived,
			ManuallyArchived: true,
			Phase:            "待验收",
			StationID:        domain.StationOrca,
			SessionID:        "orca_old_session",
			SourceStatus:     "待确认",
			SourceAssignee:   "冯彰显",
			SourceUpdateMsg:  "云效工作项已转派给「陈念鹏」（当前状态：待确认），建议确认是否中止或归档",
			SourceChanged:    true,
			CreatedAt:        now.Add(-24 * time.Hour),
			UpdatedAt:        now.Add(-2 * time.Hour),
		},
		{
			ID:               "t_normal_manual_archive",
			Source:           domain.SourceYunxiao,
			ExternalID:       "ext_manual_only",
			Title:            "普通手动归档任务",
			Status:           domain.StatusArchived,
			ManuallyArchived: true,
			SourceStatus:     "待确认",
			SourceAssignee:   "冯彰显",
			CreatedAt:        now.Add(-24 * time.Hour),
			UpdatedAt:        now.Add(-2 * time.Hour),
		},
	}
	for _, tk := range seed {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask(%s): %v", tk.ID, err)
		}
	}

	adapter := &fakeAdapter{
		id:   "yunxiao",
		name: "云效工作项",
		items: []domain.Task{
			{
				Source:         domain.SourceYunxiao,
				ExternalID:     "ext_1537",
				Title:          "V1.2正式版-一直无法保存及发布作品",
				Status:         domain.StatusInbox,
				SourceStatus:   "待确认",
				SourceAssignee: "冯彰显",
			},
			{
				Source:         domain.SourceYunxiao,
				ExternalID:     "ext_manual_only",
				Title:          "普通手动归档任务",
				Status:         domain.StatusInbox,
				SourceStatus:   "待确认",
				SourceAssignee: "冯彰显",
			},
		},
	}
	syncer := NewSyncer(st, adapter)
	if _, _, ok := syncer.SyncByIDWithNew(ctx, domain.AppSettings{}, "yunxiao"); !ok {
		t.Fatalf("SyncByIDWithNew returned ok=false")
	}

	gotBack, err := st.GetTask(ctx, "t_reassigned_back")
	if err != nil || gotBack == nil {
		t.Fatalf("GetTask(t_reassigned_back): %v", err)
	}
	if gotBack.Status != domain.StatusInbox {
		t.Fatalf("expected reassigned-back task to auto-restore to inbox, got %s", gotBack.Status)
	}
	if gotBack.ManuallyArchived || gotBack.Phase != "" || gotBack.HandedOffTo != "" {
		t.Fatalf("expected stale archive/phase cleared, got manual=%v phase=%q handedOff=%q",
			gotBack.ManuallyArchived, gotBack.Phase, gotBack.HandedOffTo)
	}
	if gotBack.SessionID != "orca_old_session" {
		t.Fatalf("expected prior resumable SessionID preserved so re-dispatch continues historical session, got %q", gotBack.SessionID)
	}
	if !strings.Contains(gotBack.SourceUpdateMsg, "陈念鹏") || !strings.Contains(gotBack.SourceUpdateMsg, "重新转派给你") {
		t.Fatalf("expected fresh reassigned-back notice, got %q", gotBack.SourceUpdateMsg)
	}

	gotManual, err := st.GetTask(ctx, "t_normal_manual_archive")
	if err != nil || gotManual == nil {
		t.Fatalf("GetTask(t_normal_manual_archive): %v", err)
	}
	if gotManual.Status != domain.StatusArchived {
		t.Fatalf("expected ordinary manually-archived task to stay archived, got %s", gotManual.Status)
	}
}

func TestYunxiaoCloseSkipsUpdateWhenStatusAlreadyMatches(t *testing.T) {
	ctx := context.Background()
	var (
		mu          sync.Mutex
		updateCalls int
		cmtCalls    int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-same-st")
		if req.Method == "initialize" {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`))
			return
		}
		name := strAny(req.Params["name"])
		switch {
		case strings.HasSuffix(name, "get_work_item"):
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"{\"id\":\"wi_1\",\"status\":{\"id\":\"100011\",\"name\":\"开发完成\"},\"workitemType\":{\"id\":\"wt_req\"}}"}]}}`))
		case strings.HasSuffix(name, "get_work_item_workflow"):
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"{\"statuses\":[{\"id\":\"100010\",\"name\":\"开发中\"},{\"id\":\"100011\",\"name\":\"开发完成\"},{\"id\":\"100014\",\"name\":\"已完成\"}]}"}]}}`))
		case strings.HasSuffix(name, "create_work_item_comment"):
			mu.Lock()
			cmtCalls++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"{\"id\":\"cmt_1\"}"}]}}`))
		case strings.HasSuffix(name, "update_work_item"):
			mu.Lock()
			updateCalls++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"{\"ok\":true}"}]}}`))
		default:
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"{}"}]}}`))
		}
	}))
	defer srv.Close()

	ya := &YunxiaoAdapter{}
	cfg := domain.AppSettings{YunxiaoEndpoint: srv.URL, YunxiaoToken: "tok"}
	task := domain.Task{
		ID:                   "t_same_st",
		Source:               domain.SourceYunxiao,
		ExternalID:           "wi_1",
		SourceOrgID:          "org_1",
		SourceProjectID:      "proj_1",
		SourceWorkItemTypeID: "wt_req",
		SourceStatusID:       "100011",
		SourceStatus:         "开发完成",
	}

	// 1. Target status equals live status ("开发完成"): comment posts, update_work_item is SKIPPED!
	rid, rname, err := ya.CloseRemoteTask(ctx, cfg, task, "已完成验收", "100011", "开发完成")
	if err != nil || rid != "100011" || rname != "开发完成" {
		t.Fatalf("CloseRemoteTask same-status failed: rid=%q rname=%q err=%v", rid, rname, err)
	}
	if cmtCalls != 1 || updateCalls != 0 {
		t.Fatalf("expected 1 comment and 0 status updates when already at target status, got cmt=%d update=%d", cmtCalls, updateCalls)
	}

	// 2. WritebackWithStatus same status: also skips update_work_item!
	_, _, _, err = ya.WritebackWithStatus(ctx, cfg, task, "", "100011", "开发完成")
	if err != nil {
		t.Fatalf("WritebackWithStatus same-status failed: %v", err)
	}
	if updateCalls != 0 {
		t.Fatalf("expected 0 status updates on WritebackWithStatus same-status, got %d", updateCalls)
	}

	// 3. Target status differs ("已完成"): DOES call update_work_item!
	rid2, rname2, err := ya.CloseRemoteTask(ctx, cfg, task, "", "100014", "已完成")
	if err != nil || rid2 != "100014" || rname2 != "已完成" {
		t.Fatalf("CloseRemoteTask different-status failed: rid=%q rname=%q err=%v", rid2, rname2, err)
	}
	if updateCalls != 1 {
		t.Fatalf("expected 1 status update when status differs, got %d", updateCalls)
	}
}

func TestSyncerReviewReassignedAutoMovesToHandedOff(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()
	now := time.Now().UTC()

	// Seed a StatusReview task (simulating agent just finished transferring WTFP-1660 to 陈念鹏 in chat)
	reviewTask := domain.Task{
		ID:              "t_rev_handoff",
		Source:          domain.SourceYunxiao,
		ExternalID:      "ext_rev_1660",
		Title:           "oona-首页样式",
		Status:          domain.StatusReview,
		Phase:           "待验收",
		SourceStatus:    "待确认",
		SourceAssignee:  "冯彰显",
		SourceChanged:   true,
		SourceUpdateMsg: "云效工作项已转派给「陈念鹏」（当前状态：待确认），建议确认是否中止或归档",
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := st.SaveTask(ctx, reviewTask); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	ad := &inspectingFakeAdapter{
		fakeAdapter: fakeAdapter{id: "yunxiao", name: "云效工作项", items: nil},
		inspections: map[string]RemoteTaskInspection{
			"ext_rev_1660": {Kind: RemoteStateReassigned, StatusID: "28", StatusName: "待确认", Assignee: "陈念鹏", AssigneeID: "u_cnp"},
		},
	}
	syncer := NewSyncer(st, ad)
	changed, info := syncer.InspectSingleTask(ctx, domain.DefaultSettings(), reviewTask.ID)
	if !changed || info.Kind != RemoteStateReassigned {
		t.Fatalf("expected InspectSingleTask changed=true kind=reassigned, got changed=%v kind=%s", changed, info.Kind)
	}
	got, err := st.GetTask(ctx, reviewTask.ID)
	if err != nil || got == nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.Status != domain.StatusArchived || got.ManuallyArchived || got.HandedOffTo != "陈念鹏" || got.Phase != "已转交给 陈念鹏" || got.SourceChanged {
		t.Fatalf("expected seamless auto-handoff into 已转交 with no warning banner, got st=%s manual=%v handoff=%q phase=%q srcChanged=%v msg=%q",
			got.Status, got.ManuallyArchived, got.HandedOffTo, got.Phase, got.SourceChanged, got.SourceUpdateMsg)
	}
}

func TestLocalOnlyDoneAndPostCloseGraceNeverBounceToIncoming(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()
	now := time.Now().UTC()

	// 1. Local-only completed DingTalk-Dida task (even if legacy code set SourceStatus="已完成", WritebackStatus=none)
	localDone := domain.Task{
		ID:              "dt_local_done_1",
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "ext_dt_local_1",
		SourceProjectID: "proj_1",
		Title:           "仅本地完成钉钉滴答任务",
		Status:          domain.StatusDone,
		Phase:           "已手动完成",
		SourceStatus:    "已完成",
		SourceStatusID:  "completed",
		WritebackStatus: domain.WritebackNone,
		CompletedAt:     &now,
		LastSyncedAt:    &now,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	// 2. Just-synced completed Dida task hit 2s later by a stale in-flight sync still reporting "未完成"
	justClosed := domain.Task{
		ID:              "dt_just_closed_1",
		Source:          domain.SourceDida,
		ExternalID:      "ext_dida_race_1",
		SourceProjectID: "proj_1",
		Title:           "刚同步完成遇到竞态的滴答任务",
		Status:          domain.StatusDone,
		Phase:           "已流转：已完成",
		SourceStatus:    "已完成",
		SourceStatusID:  "completed",
		WritebackStatus: domain.WritebackSucceeded,
		CompletedAt:     &now,
		LastSyncedAt:    &now,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	for _, tk := range []domain.Task{localDone, justClosed} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	ad := &fakeAdapter{
		id:   "dida365",
		name: "滴答清单",
		items: []domain.Task{
			{Source: domain.SourceDingTalkDida, ExternalID: "ext_dt_local_1", SourceProjectID: "proj_1", Title: localDone.Title, Status: domain.StatusInbox, SourceStatus: "未完成", SourceStatusID: "undone"},
			{Source: domain.SourceDida, ExternalID: "ext_dida_race_1", SourceProjectID: "proj_1", Title: justClosed.Title, Status: domain.StatusInbox, SourceStatus: "未完成", SourceStatusID: "undone"},
		},
	}
	syncer := NewSyncer(st, ad)
	_, newlyAdded := syncer.SyncAllWithNew(ctx, domain.DefaultSettings())
	if len(newlyAdded) != 0 {
		t.Fatalf("expected 0 incoming/reopened tasks, got %d: %+v", len(newlyAdded), newlyAdded)
	}
	for _, id := range []string{localDone.ID, justClosed.ID} {
		got, _ := st.GetTask(ctx, id)
		if got == nil || got.Status != domain.StatusDone {
			t.Fatalf("expected %s to stay StatusDone without bouncing back, got %+v", id, got)
		}
	}
}

func TestJustHandedOffTaskNeverBouncesBackOnInFlightSync(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open store: %v", err)
	}
	defer st.Close()
	now := time.Now().UTC()
	oldHandoff := now.Add(-2 * time.Minute)

	// 1. Task handed off 2 seconds ago -> stale in-flight sync still reporting self must NOT bounce it back!
	recentHandoff := domain.Task{
		ID:               "tsk_ho_recent",
		Source:           domain.SourceYunxiao,
		ExternalID:       "ext_1694_recent",
		Title:            "刚转派给曹胜东的缺陷",
		Status:           domain.StatusArchived,
		Phase:            "已转交给 曹胜东",
		SourceStatus:     "待确认",
		SourceAssignee:   "曹胜东",
		SourceAssigneeID: "u_csd",
		HandedOffTo:      "曹胜东",
		HandedOffToID:    "u_csd",
		HandedOffAt:      &now,
		LastSyncedAt:     &now,
		CreatedAt:        now.Add(-time.Hour),
		UpdatedAt:        now,
	}
	// 2. Task handed off 2 minutes ago -> colleague really transferred it back -> MUST auto-restore to inbox!
	realReturn := domain.Task{
		ID:               "tsk_ho_return",
		Source:           domain.SourceYunxiao,
		ExternalID:       "ext_1694_return",
		Title:            "同事两分钟后真转回的缺陷",
		Status:           domain.StatusArchived,
		Phase:            "已转交给 曹胜东",
		SourceStatus:     "待确认",
		SourceAssignee:   "曹胜东",
		SourceAssigneeID: "u_csd",
		HandedOffTo:      "曹胜东",
		HandedOffToID:    "u_csd",
		HandedOffAt:      &oldHandoff,
		LastSyncedAt:     &oldHandoff,
		CreatedAt:        now.Add(-time.Hour),
		UpdatedAt:        oldHandoff,
	}
	for _, tk := range []domain.Task{recentHandoff, realReturn} {
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", tk.ID, err)
		}
	}

	ad := &fakeAdapter{
		id:   "yunxiao",
		name: "云效工作项",
		items: []domain.Task{
			{Source: domain.SourceYunxiao, ExternalID: "ext_1694_recent", Title: recentHandoff.Title, Status: domain.StatusInbox, SourceStatus: "待确认", SourceAssignee: "冯彰显", SourceAssigneeID: "u_me"},
			{Source: domain.SourceYunxiao, ExternalID: "ext_1694_return", Title: realReturn.Title, Status: domain.StatusInbox, SourceStatus: "待确认", SourceAssignee: "冯彰显", SourceAssigneeID: "u_me"},
		},
	}
	syncer := NewSyncer(st, ad)
	syncer.SyncAll(ctx, domain.DefaultSettings())

	gotRecent, _ := st.GetTask(ctx, recentHandoff.ID)
	if gotRecent == nil || gotRecent.Status != domain.StatusArchived || gotRecent.HandedOffTo != "曹胜东" || gotRecent.SourceAssignee != "曹胜东" {
		t.Fatalf("expected recently handed-off task to stay in 已转交 without bouncing back, got st=%s handoff=%q asg=%q msg=%q",
			gotRecent.Status, gotRecent.HandedOffTo, gotRecent.SourceAssignee, gotRecent.SourceUpdateMsg)
	}
	gotReturn, _ := st.GetTask(ctx, realReturn.ID)
	if gotReturn == nil || gotReturn.Status != domain.StatusInbox || gotReturn.HandedOffTo != "" || !strings.Contains(gotReturn.SourceUpdateMsg, "已由「曹胜东」重新转派给你") {
		t.Fatalf("expected genuinely returned task after grace window to restore to inbox, got st=%s handoff=%q msg=%q",
			gotReturn.Status, gotReturn.HandedOffTo, gotReturn.SourceUpdateMsg)
	}
}

func TestBuildRequiredCustomFieldValues(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 30, 0, 0, time.Local)
	rawTechOpt := `[
		{"id":"subject","name":"标题","type":"NativeField","format":"string","required":true},
		{"id":"assignedTo","name":"负责人","type":"NativeField","format":"user","required":true},
		{"id":"priority","name":"优先级","type":"SystemCustomField","format":"list","defaultValue":"91dc3ae27dcfe3e6e2329cd1ec","required":true},
		{"id":"79","name":"计划开始时间","type":"SystemCustomField","format":"date","defaultValue":"","required":true},
		{"id":"80","name":"计划完成时间","type":"SystemCustomField","format":"date","defaultValue":"","required":true},
		{"id":"101586","name":"预计工时","type":"SystemCustomField","format":"float","defaultValue":"","required":true},
		{"id":"595178dcef9cdf6a9b44ffba51","name":"需求等级","type":"CustomField","format":"list","defaultValue":"","required":true,"options":[{"id":"C","value":"C","displayValue":"C"},{"id":"B","value":"B","displayValue":"B"},{"id":"A","value":"A","displayValue":"A"}]},
		{"id":"sumPlanedLaborHour","name":"预计工时汇总","type":"SystemCustomField","format":"auto","required":true}
	]`
	fields := parseYunxiaoFieldConfigs(rawTechOpt)
	cf, dateEndIDs := buildRequiredCustomFieldValues(fields, "u_1", "排查作品预览接口", "今日 12:00", now)
	if cf["79"] != "2026-12-14" || cf["80"] != "2026-12-14" {
		t.Fatalf("expected start=2026-12-14 end=2026-12-14 for 今日 12:00, got 79=%q 80=%q", cf["79"], cf["80"])
	}
	if cf["101586"] != "4" {
		t.Fatalf("expected default estimated effort 4, got %q", cf["101586"])
	}
	if cf["priority"] != "91dc3ae27dcfe3e6e2329cd1ec" {
		t.Fatalf("expected priority default preserved, got %q", cf["priority"])
	}
	if cf["595178dcef9cdf6a9b44ffba51"] != "B" {
		t.Fatalf("expected list default option B, got %q", cf["595178dcef9cdf6a9b44ffba51"])
	}
	if _, hasAuto := cf["sumPlanedLaborHour"]; hasAuto {
		t.Fatalf("read-only auto field must not be populated")
	}
	if _, hasNative := cf["subject"]; hasNative {
		t.Fatalf("native field subject must not be in customFieldValues")
	}
	if dateEndIDs["79"] != false || dateEndIDs["80"] != true {
		t.Fatalf("unexpected dateEndIDs: %+v", dateEndIDs)
	}

	// Empty due date defaults end date to tomorrow
	cf2, _ := buildRequiredCustomFieldValues(fields, "u_1", "排查作品预览接口", "", now)
	if cf2["80"] != "2026-12-15" {
		t.Fatalf("expected end=2026-12-15 when parent due empty, got %q", cf2["80"])
	}
}

func TestYunxiaoCreateLinkedSubWorkItemAutoFillsRequiredCustomFieldsAndRetries(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	fieldCfgCalls := 0
	createCalls := 0
	var seenCF []map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if req.Method == "initialize" {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`))
			return
		}
		name := strAny(req.Params["name"])
		args, _ := req.Params["arguments"].(map[string]any)
		switch {
		case strings.HasSuffix(name, "get_work_item_type_field_config"):
			mu.Lock()
			fieldCfgCalls++
			mu.Unlock()
			payload := `[{"id":"79","name":"计划开始时间","type":"SystemCustomField","format":"date","defaultValue":"","required":true},{"id":"80","name":"计划完成时间","type":"SystemCustomField","format":"date","defaultValue":"","required":true},{"id":"101586","name":"预计工时","type":"SystemCustomField","format":"float","defaultValue":"","required":true}]`
			b, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      2,
				"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": payload}}},
			})
			_, _ = w.Write(b)
		case strings.HasSuffix(name, "create_work_item"):
			mu.Lock()
			createCalls++
			callNo := createCalls
			cf, _ := args["customFieldValues"].(map[string]any)
			cp := map[string]any{}
			for k, v := range cf {
				cp[k] = v
			}
			seenCF = append(seenCF, cp)
			mu.Unlock()
			// First call: simulate Yunxiao rejecting date format without HH:mm:ss
			if callNo == 1 {
				_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"isError":true,"content":[{"type":"text","text":"Yunxiao API error (400): 字段【计划开始时间】日期格式错误"}]}}`))
				return
			}
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"{\"id\":\"wi_new_1\",\"serialNumber\":\"WTFP-1800\"}"}]}}`))
		default:
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"{}"}]}}`))
		}
	}))
	defer srv.Close()

	ya := &YunxiaoAdapter{}
	cfg := domain.AppSettings{
		YunxiaoEndpoint: srv.URL,
		YunxiaoToken:    "tok",
		YunxiaoOrgID:    "org_1",
	}
	parent := domain.Task{
		ID:    "t_dt_1",
		Title: "排查作品预览接口成功率0的问题",
		DueAt: "今日 12:00",
	}
	res, err := ya.CreateLinkedSubWorkItem(ctx, cfg, parent, CreateLinkedWorkItemRequest{
		ProjectID:        "proj_1",
		Title:            "bffoona：排查作品预览接口成功率 0 的原因并修复",
		AssigneeID:       "u_gyh",
		WorkitemCategory: "Task",
		WorkitemTypeID:   "wt_tech_opt",
	})
	if err != nil {
		t.Fatalf("CreateLinkedSubWorkItem failed: %v", err)
	}
	if res.WorkitemID != "wi_new_1" || res.SerialNumber != "WTFP-1800" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if fieldCfgCalls != 1 || createCalls != 2 {
		t.Fatalf("expected 1 fieldConfig call and 2 create calls (with date retry), got fieldCfg=%d create=%d", fieldCfgCalls, createCalls)
	}
	if len(seenCF) != 2 || len(strAny(seenCF[0]["79"])) != 10 || !strings.HasSuffix(strAny(seenCF[1]["79"]), " 00:00:00") || !strings.HasSuffix(strAny(seenCF[1]["80"]), " 23:59:59") {
		t.Fatalf("expected date format retry from YYYY-MM-DD to YYYY-MM-DD HH:mm:ss, seen=%+v", seenCF)
	}

	// Second creation with same workitemTypeId must hit fieldConfigCache (still 1 fieldConfig call)
	if _, err := ya.CreateLinkedSubWorkItem(ctx, cfg, parent, CreateLinkedWorkItemRequest{
		ProjectID:        "proj_1",
		Title:            "第二条技术优化",
		AssigneeID:       "u_gyh",
		WorkitemCategory: "Task",
		WorkitemTypeID:   "wt_tech_opt",
	}); err != nil {
		t.Fatalf("second CreateLinkedSubWorkItem failed: %v", err)
	}
	if fieldCfgCalls != 1 {
		t.Fatalf("expected cached field config (1 call total), got %d", fieldCfgCalls)
	}
}

func TestUploadYunxiaoWorkitemAttachments(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	pngPath := filepath.Join(dir, "shot.png")
	txtPath := filepath.Join(dir, "spec.txt")
	svgPath := filepath.Join(dir, "icon.svg")
	if err := os.WriteFile(pngPath, []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}, 0o644); err != nil {
		t.Fatalf("write png: %v", err)
	}
	if err := os.WriteFile(txtPath, []byte("hello spec"), 0o644); err != nil {
		t.Fatalf("write txt: %v", err)
	}
	if err := os.WriteFile(svgPath, []byte("<svg></svg>"), 0o644); err != nil {
		t.Fatalf("write svg: %v", err)
	}

	var mu sync.Mutex
	var uploadedNames []string
	var updatedDesc string
	var updatedFmt string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		if req.Method == "initialize" {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":"2025-03-26","capabilities":{}}}`))
			return
		}
		name := strAny(req.Params["name"])
		args, _ := req.Params["arguments"].(map[string]any)
		switch {
		case strings.HasSuffix(name, "get_work_item_type_field_config"):
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"[]"}]}}`))
		case strings.HasSuffix(name, "create_work_item"):
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"{\"id\":\"wi_att_1\",\"serialNumber\":\"WTFP-1801\"}"}]}}`))
		case strings.HasSuffix(name, "create_workitem_attachment"):
			fn := strAny(args["fileName"])
			fc := strAny(args["fileContent"])
			if fc == "" {
				t.Errorf("expected base64 fileContent for %s", fn)
			}
			mu.Lock()
			uploadedNames = append(uploadedNames, fn)
			mu.Unlock()
			payload := fmt.Sprintf(`{"fileName":%q,"embedMarkdown":"![%s](https://cdn.example/%s)"}`, fn, fn, fn)
			b, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      2,
				"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": payload}}},
			})
			_, _ = w.Write(b)
		case strings.HasSuffix(name, "update_work_item"):
			fields, _ := args["updateWorkItemFields"].(map[string]any)
			mu.Lock()
			updatedDesc = strAny(fields["description"])
			updatedFmt = strAny(fields["formatType"])
			mu.Unlock()
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"{\"ok\":true}"}]}}`))
		default:
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":2,"result":{"content":[{"type":"text","text":"{}"}]}}`))
		}
	}))
	defer srv.Close()

	ya := &YunxiaoAdapter{}
	cfg := domain.AppSettings{
		YunxiaoEndpoint: srv.URL,
		YunxiaoToken:    "tok",
		YunxiaoOrgID:    "org_1",
	}
	parent := domain.Task{ID: "t_dt_att", Source: domain.SourceDingTalkDida, Title: "钉钉带图需求"}
	res, err := ya.CreateLinkedSubWorkItem(ctx, cfg, parent, CreateLinkedWorkItemRequest{
		ProjectID:        "proj_1",
		Title:            "排查预览失败",
		Description:      "排查正文",
		AssigneeID:       "u_1",
		WorkitemCategory: "Task",
		WorkitemTypeID:   "wt_1",
		Attachments: []domain.SplitRefFile{
			{Name: "shot.png", StoredPath: pngPath, IsImage: true},
			{Name: "spec.txt", StoredPath: txtPath, IsImage: false},
			{Name: "icon.svg", StoredPath: svgPath, IsImage: true},
		},
	})
	if err != nil {
		t.Fatalf("CreateLinkedSubWorkItem with attachments failed: %v", err)
	}
	if len(uploadedNames) != 2 || uploadedNames[0] != "shot.png" || uploadedNames[1] != "spec.txt" {
		t.Fatalf("expected shot.png and spec.txt uploaded (skipping svg), got %v", uploadedNames)
	}
	if !strings.Contains(res.RelationWarning, ".svg") {
		t.Fatalf("expected svg unsupported warning, got %q", res.RelationWarning)
	}
	if updatedFmt != "MARKDOWN" || !strings.Contains(updatedDesc, "排查正文") || !strings.Contains(updatedDesc, "![shot.png](https://cdn.example/shot.png)") {
		t.Fatalf("expected description updated with embedded image markdown, fmt=%q desc=%q", updatedFmt, updatedDesc)
	}
	if strings.Contains(updatedDesc, "spec.txt") {
		t.Fatalf("non-image file should not be embedded as markdown image, desc=%q", updatedDesc)
	}
}

func TestHelperAIHealthRankingAndConfigErrorDetection(t *testing.T) {
	ResetHelperHealthForTest()
	defer ResetHelperHealthForTest()

	for _, msg := range []string{
		"Error: Authentication required. Please run 'agent login' first",
		"ERROR: The 'gpt-6.3-astra' model is not supported when using Codex with a ChatGPT account.",
	} {
		if !isHardHelperConfigErr(msg) {
			t.Fatalf("expected %q to be classified as hard config/auth error", msg)
		}
	}
	for _, benign := range []string{
		"network connection reset by peer",
		`[claude-code:unrecognized_model] {"model":"group/group[1m]","query_source":"sdk"}`,
	} {
		if isHardHelperConfigErr(benign) {
			t.Fatalf("benign/transient message %q must not be classified as hard config error", benign)
		}
	}
	if got := agents.ExtractConciseCLIError("orca-agent-view: hooks module not loaded\n[claude-code:unrecognized_model] {\"model\":\"group/group[1m]\",\"query_source\":\"sdk\"}\n"); got != "" {
		t.Fatalf("expected benign-only stderr to return empty concise error, got %q", got)
	}

	// Simulate Codex & Cursor failing with config/auth errors, Claude timing out, and Antigravity succeeding.
	recordHelperFailure(string(domain.StationCodex), false, "ERROR: The 'gpt-6.3-astra' model is not supported")
	recordHelperFailure(string(domain.StationCursor), false, "Authentication required. Please run 'agent login'")
	recordHelperFailure(string(domain.StationClaude), true, "timeout")
	recordHelperSuccess(string(domain.StationAgy))

	hAgy := getHelperHealth(string(domain.StationAgy))
	hCodex := getHelperHealth(string(domain.StationCodex))
	hClaude := getHelperHealth(string(domain.StationClaude))
	if hAgy.lastSuccessAt.IsZero() || !hAgy.cooldownUntil.IsZero() {
		t.Fatalf("expected agy healthy with lastSuccessAt set, got %+v", hAgy)
	}
	if !hCodex.hardFailure || !time.Now().Before(hCodex.cooldownUntil) {
		t.Fatalf("expected codex in hard cooldown, got %+v", hCodex)
	}
	if hClaude.hardFailure || !time.Now().Before(hClaude.cooldownUntil) {
		t.Fatalf("expected claude in soft timeout cooldown, got %+v", hClaude)
	}
}

func TestYunxiaoSprintsSortedNewestFirstAndDefaultSprintResolved(t *testing.T) {
	raw := `{"items":[
		{"id":"sp_131","name":"oona-1.3.1","status":"DOING","startDate":"2026-11-01","endDate":"2026-11-30"},
		{"id":"sp_140","name":"OONA-1.4.0","status":"DOING","startDate":"2026-12-01","endDate":"2026-12-25"},
		{"id":"sp_150","name":"OONA-1.5.0","status":"TODO","startDate":"2027-01-01","endDate":"2027-01-31"}
	]}`
	sprints := parseYunxiaoSprints(raw)
	if len(sprints) != 3 {
		t.Fatalf("expected 3 sprints, got %d", len(sprints))
	}
	if sprints[0].ID != "sp_140" || sprints[1].ID != "sp_131" || sprints[2].ID != "sp_150" {
		t.Fatalf("expected DOING sorted newest-first then TODO, got %+v", sprints)
	}
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	// Closed/unknown parent sprint -> falls back to newest active DOING sprint (sp_140)
	if got := resolveDefaultYunxiaoSprintID("sp_closed_120", sprints, now); got != "sp_140" {
		t.Fatalf("expected closed parent sprint fallback to sp_140, got %q", got)
	}
	// Expired DOING parent sprint (>7d past endDate) -> falls back to newest active DOING sprint (sp_140)
	if got := resolveDefaultYunxiaoSprintID("sp_131", sprints, now); got != "sp_140" {
		t.Fatalf("expected expired parent sprint sp_131 fallback to sp_140, got %q", got)
	}
	// Active current parent sprint -> kept
	if got := resolveDefaultYunxiaoSprintID("sp_140", sprints, now); got != "sp_140" {
		t.Fatalf("expected active parent sprint sp_140 kept, got %q", got)
	}
	// Upcoming TODO parent sprint -> kept
	if got := resolveDefaultYunxiaoSprintID("sp_150", sprints, now); got != "sp_150" {
		t.Fatalf("expected TODO parent sprint sp_150 kept, got %q", got)
	}
}

func TestDingTalkDMSelfReviewCueStrategyA(t *testing.T) {
	// 1. IsSelfReviewCue precision: matches explicit self review cues, rejects bare acks & negations
	for _, pos := range []string{"好，我看下", "我看下", "好的 我看看", "收到，我确认下", "ok，先看下", "好，看下", "稍后看下", "我核对一下"} {
		if !IsSelfReviewCue(pos) {
			t.Fatalf("expected IsSelfReviewCue(%q)=true", pos)
		}
	}
	for _, neg := range []string{"好", "好的", "收到", "ok", "嗯", "谢谢", "知道了", "不用看了", "看过了", "先不看", "没看下"} {
		if IsSelfReviewCue(neg) {
			t.Fatalf("expected IsSelfReviewCue(%q)=false", neg)
		}
	}

	// 2. ShouldAcceptDingTalkEventWithOptions admits DM self-review cues even outside 10m recentInbound,
	// while still rejecting pure acks and non-active group self-replies.
	cfg := domain.AppSettings{
		DingTalkWatchDirect:    true,
		DingTalkWatchGroup:     true,
		DingTalkWatchSelfReply: true,
		DingTalkActiveDays:     []int{1, 2, 3, 4, 5, 6, 7},
		DingTalkStartTime:      "00:00",
		DingTalkEndTime:        "23:59",
	}
	now := time.Date(2026, 12, 24, 9, 59, 34, 0, time.Local)
	selfReview := DingTalkEventMeta{
		MsgID:     "msgl9QeNvciBX1QF5KjTfe96Q==",
		CID:       "cidOwen",
		ConvName:  "Owen",
		Sender:    "冯彰显(黄芥子)",
		Text:      "好，我看下",
		CreatedAt: "2026-12-24 09:59:34",
		IsSelf:    true,
	}
	if eff, ok := ShouldAcceptDingTalkEventWithOptions("direct", selfReview, cfg, nil, false, now, false); !ok || eff != "self-reply" {
		t.Fatalf("expected DM self-review cue admitted as self-reply, got eff=%q ok=%v", eff, ok)
	}
	bareAck := selfReview
	bareAck.Text = "收到"
	if _, ok := ShouldAcceptDingTalkEventWithOptions("direct", bareAck, cfg, nil, false, now, false); ok {
		t.Fatalf("expected bare ack in DM without active todo to remain rejected")
	}
	if _, ok := ShouldAcceptDingTalkEventWithOptions("group", selfReview, cfg, nil, false, now, false); ok {
		t.Fatalf("expected group self-review cue without active todo/recentInbound to remain rejected")
	}

	// 3. HasRecentPeerReviewableShare detects Owen's 09:01 doc card + 09:02 follow-up from 58 minutes earlier
	// and rejects when no reviewable share exists in the recent window.
	owenDoc := DingTalkEventMeta{
		MsgID:         "msgIJSWfExmMhXluaLI3OrKCQ==",
		CID:           "cidOwen",
		ConvName:      "Owen",
		Sender:        "Owen",
		Text:          "OONA 推荐数据简报（2026-12-23）\n创建者：Owen\nhttps://alidocs.dingtalk.com/i/nodes/QG53mjyd80R7k1X7sKy2mMx3V6zbX04v",
		CreatedAt:     "2026-12-24 09:01:12",
		IsFileOrMedia: true,
	}
	owenNote := DingTalkEventMeta{
		MsgID:     "msgsi/xqHJKOKKh+lFjtreMzQ==",
		CID:       "cidOwen",
		ConvName:  "Owen",
		Sender:    "Owen",
		Text:      "优化后P50与P95有一些上涨，进一步优化了一下，准备测试",
		CreatedAt: "2026-12-24 09:02:13",
	}
	ctxMsgs := []DingTalkEventMeta{owenDoc, owenNote, selfReview}
	okShare, burst := HasRecentPeerReviewableShare(selfReview, ctxMsgs, 6*time.Hour)
	if !okShare || len(burst) != 2 {
		t.Fatalf("expected 2-msg peer share burst (doc card + note), got ok=%v len=%d", okShare, len(burst))
	}
	if okNoShare, _ := HasRecentPeerReviewableShare(selfReview, []DingTalkEventMeta{owenNote, selfReview}, 6*time.Hour); okNoShare {
		t.Fatalf("expected plain text without doc/link/media not to qualify as peer reviewable share")
	}

	// 4. Offline fallback & context burst selection both produce a clean review task carrying the doc link.
	dec := fallbackDingTalkTriage(DingTalkTriageInput{
		EventKind:   "self-reply",
		Meta:        selfReview,
		ContextMsgs: ctxMsgs,
	})
	if dec.Action != "create" || !strings.Contains(dec.Title, "OONA 推荐数据简报") {
		t.Fatalf("expected fallback create for DM doc review cue, got %+v", dec)
	}
	body := FormatDingTalkTaskBody(selfReview, dec, ctxMsgs)
	if !strings.Contains(body, "https://alidocs.dingtalk.com/i/nodes/QG53mjyd80R7k1X7sKy2mMx3V6zbX04v") ||
		!strings.Contains(body, "优化后P50与P95有一些上涨") {
		t.Fatalf("expected formatted task body to include Owen's doc link and explanation, got:\n%s", body)
	}
}

func TestDingTalkGroupSelfActionTakeoverStrategyB(t *testing.T) {
	// 1. IsSelfActionTakeoverCue precision: matches explicit active takeovers, rejects acks, Strategy A review cues, questions, negations, and past-tense completions.
	for _, pos := range []string{"我给你改吧。", "我来处理", "好，我帮你开一下", "交给我吧", "这个我来修下", "我马上查一下", "我接了", "我来部署", "我来调一下"} {
		if !IsSelfActionTakeoverCue(pos) {
			t.Fatalf("expected IsSelfActionTakeoverCue(%q)=true", pos)
		}
	}
	for _, neg := range []string{"好", "好的", "收到", "好，我看下", "我看下", "我给你改吗？", "我不改", "我改不了", "我没时间处理", "我给你改好了", "我刚改完", "我改了个字段", "我发了个截图", "已经处理好了"} {
		if IsSelfActionTakeoverCue(neg) {
			t.Fatalf("expected IsSelfActionTakeoverCue(%q)=false", neg)
		}
	}

	// 2. ShouldAcceptDingTalkEventWithOptions admits group self-takeover even without active todo or @me recentInbound,
	// while still rejecting ignored groups and bare acks.
	cfg := domain.AppSettings{
		DingTalkWatchDirect:    true,
		DingTalkWatchGroup:     true,
		DingTalkWatchSelfReply: true,
		DingTalkIgnoreKeywords: []string{"告警"},
		DingTalkActiveDays:     []int{1, 2, 3, 4, 5, 6, 7},
		DingTalkStartTime:      "00:00",
		DingTalkEndTime:        "23:59",
	}
	now := time.Date(2026, 12, 24, 22, 59, 28, 0, time.Local)
	selfTakeover := DingTalkEventMeta{
		MsgID:     "msgOEmYgFZtHBhL85/98lyTDA==",
		CID:       "cidm3HKTghgOXi5NoS+wl0aPQ==",
		ConvName:  "OONA压测",
		Sender:    "冯彰显(黄芥子)",
		Text:      "我给你改吧。",
		CreatedAt: "2026-12-24 22:59:28",
		IsSelf:    true,
	}
	if eff, ok := ShouldAcceptDingTalkEventWithOptions("group", selfTakeover, cfg, nil, false, now, false); !ok || eff != "self-reply" {
		t.Fatalf("expected group self-takeover admitted as self-reply, got eff=%q ok=%v", eff, ok)
	}
	if eff, ok := ShouldAcceptDingTalkEventWithOptions("self-reply", selfTakeover, cfg, nil, false, now, false); !ok || eff != "self-reply" {
		t.Fatalf("expected polled self-reply takeover admitted, got eff=%q ok=%v", eff, ok)
	}
	ignoredGrp := selfTakeover
	ignoredGrp.ConvName = "线上告警群"
	if _, ok := ShouldAcceptDingTalkEventWithOptions("group", ignoredGrp, cfg, nil, false, now, false); ok {
		t.Fatalf("expected ignored alert group self-takeover to remain blocked")
	}

	// 3. HasRecentPeerActionRequest captures Liu Kekun's 2-message burst (problem + screenshot request)
	// and rejects when no substantive colleague request exists in the recent 15m window.
	peer1 := DingTalkEventMeta{
		MsgID:     "msg_lkk_1",
		CID:       selfTakeover.CID,
		ConvName:  "OONA压测",
		Sender:    "刘克昆",
		Text:      "一个服务起来的，一个服务没起来，流量打到没起来的服务，判失败了",
		CreatedAt: "2026-12-24 22:58:10",
	}
	peer2 := DingTalkEventMeta{
		MsgID:         "msgbcHf5RA8UxCGB7flmsoDVg==",
		CID:           selfTakeover.CID,
		ConvName:      "OONA压测",
		Sender:        "刘克昆",
		Text:          "谁给我一个权限，我改成一个实例[图片消息](mediaId=@lQLPJyD7mOqY7MnMq80Ch7AG1pYFtOAKMQr7wjc5HIAB)",
		CreatedAt:     "2026-12-24 22:58:49",
		IsFileOrMedia: true,
	}
	ctxMsgs := []DingTalkEventMeta{peer1, peer2, selfTakeover}
	okReq, burst := HasRecentPeerActionRequest(selfTakeover, ctxMsgs, 15*time.Minute)
	if !okReq || len(burst) != 2 {
		t.Fatalf("expected 2-msg peer request burst, got ok=%v len=%d", okReq, len(burst))
	}
	chatter := DingTalkEventMeta{
		MsgID:     "msg_chatter",
		CID:       selfTakeover.CID,
		ConvName:  "OONA压测",
		Sender:    "刘克昆",
		Text:      "哈哈",
		CreatedAt: "2026-12-24 22:59:00",
	}
	if okChatter, _ := HasRecentPeerActionRequest(selfTakeover, []DingTalkEventMeta{chatter, selfTakeover}, 15*time.Minute); okChatter {
		t.Fatalf("expected trivial chatter not to qualify as peer action request")
	}

	// 4. Offline fallback & context burst selection both produce a clean task carrying colleague's request & media.
	dec := fallbackDingTalkTriage(DingTalkTriageInput{
		EventKind:   "self-reply",
		Meta:        selfTakeover,
		ContextMsgs: ctxMsgs,
	})
	if dec.Action != "create" || !strings.Contains(dec.Title, "谁给我一个权限") {
		t.Fatalf("expected fallback create for group self-takeover, got %+v", dec)
	}
	body := FormatDingTalkTaskBody(selfTakeover, dec, ctxMsgs)
	if !strings.Contains(body, "一个服务起来的") || !strings.Contains(body, "谁给我一个权限") {
		t.Fatalf("expected formatted task body to include colleague's context burst, got:\n%s", body)
	}
}

func TestDingTalkContextThreadIsolationAcrossGroupSideThreadsAndTopicClosures(t *testing.T) {
	// 1. Busy group chat: user @陈念鹏 about More Like This in v1.4.0 right after 陈念鹏 posted v1.4.0 store submission,
	// while Protea & 王舒 were having a separate v1.5 side-thread nearby.
	trig := DingTalkEventMeta{
		MsgID:     "msg_trig_mlt",
		CID:       "cid_oona_dev",
		ConvName:  "OONA 开发沟通群",
		Sender:    "冯彰显(黄芥子)",
		Text:      "@陈念鹏(陈念鹏) 晚上提的More Like This 分来源归因上报 是已经在这个版本里了吗",
		CreatedAt: "2026-12-24 23:44:20",
		IsSelf:    true,
	}
	side1 := DingTalkEventMeta{
		MsgID:     "msg_side_1",
		CID:       "cid_oona_dev",
		ConvName:  "OONA 开发沟通群",
		Sender:    "王舒",
		Text:      "@李婷婷(Protea) 客户端下个版本加上吧或者服务器兼容也行",
		CreatedAt: "2026-12-24 23:40:10",
	}
	side2 := DingTalkEventMeta{
		MsgID:     "msg_side_2",
		CID:       "cid_oona_dev",
		ConvName:  "OONA 开发沟通群",
		Sender:    "Protea",
		Text:      "放下个版本吧",
		CreatedAt: "2026-12-24 23:40:35",
	}
	side3 := DingTalkEventMeta{
		MsgID:     "msg_side_3",
		CID:       "cid_oona_dev",
		ConvName:  "OONA 开发沟通群",
		Sender:    "Protea",
		Text:      "@王舒 给我提个优化需求，放 1.5",
		CreatedAt: "2026-12-24 23:41:00",
	}
	related := DingTalkEventMeta{
		MsgID:         "msg_cnp_140",
		CID:           "cid_oona_dev",
		ConvName:      "OONA 开发沟通群",
		Sender:        "陈念鹏",
		Text:          "[图片消息](mediaId=@lQLPJx3JDSsoXQnNBFjNBlywPbXrL2qsPpEK-8xerEz9AA)OONA v1.4.0 已提交商店审核",
		CreatedAt:     "2026-12-24 23:43:10",
		IsFileOrMedia: true,
	}
	allMsgs := []DingTalkEventMeta{side1, side2, side3, related, trig}

	// Neighbor context selector for linked contexts must keep ONLY 陈念鹏 and drop all 3 Protea/王舒 side-thread messages.
	neighbors := SelectRelatedNeighborContextMsgs(trig, allMsgs, 3)
	if len(neighbors) != 1 || neighbors[0].MsgID != "msg_cnp_140" {
		t.Fatalf("expected ONLY 陈念鹏's v1.4.0 message in related neighbors, got %+v", neighbors)
	}

	// Even if AI over-selects C1..C4 in contextIndices for a task, ResolveSelectedContextMsgs must strip the Protea/王舒 side-thread.
	overSelected := ResolveSelectedContextMsgs(
		trig,
		DingTalkTriageDecision{Action: "create", HasContextSelection: true, ContextIndices: []string{"C1", "C2", "C3", "C4"}},
		allMsgs,
		nil,
		nil,
		[]string{"冯彰显", "黄芥子"},
	)
	if len(overSelected) != 1 || overSelected[0].MsgID != "msg_cnp_140" {
		t.Fatalf("expected ResolveSelectedContextMsgs to strip Protea/王舒 side-thread, got %+v", overSelected)
	}

	// 2. DM topic-closure boundary: previous issue wrapped up ("这个好了", "其他的都好了") must NOT bleed into a new question.
	dmNewQ := DingTalkEventMeta{
		MsgID:     "msg_dm_newq",
		CID:       "cid_dm_wjj",
		ConvName:  "单聊",
		Sender:    "伍娟娟",
		Text:      "管理后台这个统计，只是查询，应该不影响什么吧",
		CreatedAt: "2026-12-24 22:15:00",
	}
	dmOld1 := DingTalkEventMeta{
		MsgID:     "msg_dm_old1",
		CID:       "cid_dm_wjj",
		ConvName:  "单聊",
		Sender:    "冯彰显(黄芥子)",
		Text:      "创作漏斗还是加载不出来",
		CreatedAt: "2026-12-24 22:10:00",
		IsSelf:    true,
	}
	dmOld2 := DingTalkEventMeta{
		MsgID:     "msg_dm_old2",
		CID:       "cid_dm_wjj",
		ConvName:  "单聊",
		Sender:    "冯彰显(黄芥子)",
		Text:      "其他的都好了",
		CreatedAt: "2026-12-24 22:12:00",
		IsSelf:    true,
	}
	dmOld3 := DingTalkEventMeta{
		MsgID:     "msg_dm_old3",
		CID:       "cid_dm_wjj",
		ConvName:  "单聊",
		Sender:    "冯彰显(黄芥子)",
		Text:      "这个好了",
		CreatedAt: "2026-12-24 22:13:00",
		IsSelf:    true,
	}
	dmAll := []DingTalkEventMeta{dmOld1, dmOld2, dmOld3, dmNewQ}
	dmSelected := ResolveSelectedContextMsgs(
		dmNewQ,
		DingTalkTriageDecision{Action: "create", HasContextSelection: true, ContextIndices: []string{"C1", "C2", "C3"}},
		dmAll,
		nil,
		nil,
		[]string{"冯彰显", "黄芥子"},
	)
	if len(dmSelected) != 0 {
		t.Fatalf("expected finished previous topic ('创作漏斗', '其他的都好了', '这个好了') stripped from new DM question, got %+v", dmSelected)
	}
	// Deterministic fallback must also stop at the closure boundary and not pull dmOld1.
	dmFallback := SelectRelevantContextBurst(dmNewQ, dmAll)
	if len(dmFallback) != 0 {
		t.Fatalf("expected deterministic burst to stop at topic closure boundary, got %+v", dmFallback)
	}
}
