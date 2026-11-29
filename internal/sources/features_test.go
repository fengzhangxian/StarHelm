package sources

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"starhelm/internal/domain"
)

func TestDingTalkAndYunxiaoProvenanceParsing(t *testing.T) {
	// 1. Real DingTalk→Dida format observed in user's database
	dtContent := "<钉钉 · 研发沟通群>\n林工 · 11-27 19:12\n\n要做：排查登录接口超时问题\n原话：线上偶发 504，麻烦今晚看下"
	parsed := ParseDingTalkFromDida("问题排查", "排查登录接口超时", dtContent, []string{"钉钉待办"}, nil)
	if !parsed.IsDingTalk {
		t.Fatalf("expected IsDingTalk=true")
	}
	if parsed.Channel != "研发沟通群" {
		t.Fatalf("expected channel 研发沟通群, got %q", parsed.Channel)
	}
	if parsed.Requester != "林工" {
		t.Fatalf("expected requester 林工, got %q", parsed.Requester)
	}
	if parsed.CreatedAt != "11-27 19:12" {
		t.Fatalf("expected createdAt 11-27 19:12, got %q", parsed.CreatedAt)
	}

	// 2. Yunxiao workitem provenance parsing (creator, assignedTo, workitemType, sprint, gmtCreate)
	rawYX := `{"items":[{
		"id":"wi_101",
		"serialNumber":"DEMO-234",
		"subject":"修复推送重复告警",
		"description":"{\"markdown\":\"详细排查日志\"}",
		"status":{"id":"100005","name":"待处理"},
		"workitemType":{"id":"wt_bug","name":"缺陷"},
		"creator":{"id":"u1","name":"李测试"},
		"assignedTo":{"id":"u2","name":"王开发"},
		"sprint":{"id":"sp1","name":"Sprint 12"},
		"gmtCreate":1764241920000
	}]}`
	wis := parseYunxiaoWorkitems(rawYX)
	if len(wis) != 1 {
		t.Fatalf("expected 1 workitem, got %d", len(wis))
	}
	w := wis[0]
	if w.Creator != "李测试" || w.Assignee != "王开发" || w.AssigneeID != "u2" || w.WorkItemTypeID != "wt_bug" || w.StatusID != "100005" || w.SprintName != "Sprint 12" || w.CreatedAt == "" {
		t.Fatalf("unexpected yunxiao provenance: %+v", w)
	}
}

func TestBuildDWSReplyArgsAndFallback(t *testing.T) {
	args, method, err := BuildDWSReplyArgs(domain.DingTalkReplyRequest{
		TargetMode: "group",
		Target:     "研发沟通群",
		Content:    "已排查定位并修复",
		AITag:      false,
	})
	if err != nil || method != "dws_group" {
		t.Fatalf("unexpected group args result: method=%s err=%v", method, err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "+send-to-group") || !strings.Contains(joined, "--ai-tag=false") || !strings.Contains(joined, "--yes") {
		t.Fatalf("unexpected group args: %s", joined)
	}

	argsDM, methodDM, err := BuildDWSReplyArgs(domain.DingTalkReplyRequest{
		TargetMode: "dm",
		Target:     "林工",
		Content:    "好的，马上看",
		AITag:      true,
	})
	if err != nil || methodDM != "dws_dm" || !strings.Contains(strings.Join(argsDM, " "), "+dm --to 林工") || !strings.Contains(strings.Join(argsDM, " "), "--ai-tag=true") {
		t.Fatalf("unexpected dm args: method=%s args=%v err=%v", methodDM, argsDM, err)
	}

	// Verify fallback when dws path is missing
	copied := ""
	cfg := domain.DefaultSettings()
	cfg.DWSPath = `Z:\nonexistent\dws_missing.exe`
	// Temporarily clear PATH so LookPath won't pick real dws during this fallback test
	t.Setenv("PATH", "")
	t.Setenv("USERPROFILE", t.TempDir())
	res, err := SendDingTalkReply(context.Background(), cfg, domain.DingTalkReplyRequest{
		TargetMode: "group",
		Target:     "测试群",
		Content:    "已修复请验证",
	}, func(text string) error {
		copied = text
		return nil
	})
	if err != nil {
		t.Fatalf("fallback returned error: %v", err)
	}
	if res.Sent || res.Method != "fallback_clipboard" || copied != "已修复请验证" {
		t.Fatalf("unexpected fallback result: %+v copied=%q", res, copied)
	}
}

func TestPolishDingTalkReplyOpenAIMock(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-test-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{
				{"message": map[string]any{"content": "林工你好，登录 504 已定位为连接池超时并完成修复，现已发布测试环境，麻烦复测确认。"}},
			},
		})
	}))
	defer srv.Close()

	cfg := domain.DefaultSettings()
	cfg.PolishBaseURL = srv.URL
	cfg.PolishAPIKey = "sk-test-key"
	cfg.PolishModel = "gpt-test"

	task := &domain.Task{
		Title:           "排查登录接口超时",
		SourceRequester: "林工",
		SourceChannel:   "研发沟通群",
	}
	res, err := PolishDingTalkReply(context.Background(), cfg, task, domain.PolishReplyRequest{
		Draft: "修好了，是连接池超时",
		Style: "tech_report",
	}, nil)
	if err != nil {
		t.Fatalf("PolishDingTalkReply failed: %v", err)
	}
	if !strings.Contains(res.Reply, "连接池超时") || !strings.Contains(res.Engine, "gpt-test") {
		t.Fatalf("unexpected polish result: %+v", res)
	}
}

func TestDownloadMediaFileConcurrentAndChatsEnvelope(t *testing.T) {
	// 1. Live `dws chat +chat-search` returns {"chats":[...]}; verify decodeJSONObjects extracts it cleanly.
	rawChats := `{"chats":[{"openConversationId":"cid123","title":"研发沟通群","memberCount":12}]}`
	objs := decodeJSONObjects(rawChats, "chats", "items", "conversations", "groups", "data", "result")
	if len(objs) != 1 || strAny(objs[0]["title"]) != "研发沟通群" || strAny(objs[0]["openConversationId"]) != "cid123" {
		t.Fatalf("expected chats envelope decoded, got %+v", objs)
	}

	// 2. Concurrent DownloadMediaFile into the same targetDir must never collide on .part temp files
	payload := []byte("\x89PNG\r\n\x1a\nconcurrent-media-payload")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dir := t.TempDir()
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			p, sz, _, err := DownloadMediaFile(context.Background(), srv.URL+"/img.png", "inline-image.png", "", dir)
			if err != nil {
				errs <- err
				return
			}
			if sz != int64(len(payload)) {
				errs <- os.ErrInvalid
				return
			}
			if _, statErr := os.Stat(p); statErr != nil {
				errs <- statErr
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent DownloadMediaFile failed: %v", err)
	}
}
