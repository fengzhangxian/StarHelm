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

	// Verify native Group Quote Reply when mentioning ONLY the quoted sender:
	// omits `--at-open-dingtalk-ids` to avoid upstream dws #1610 literal `<@openDingTalkId>` leak
	// (DingTalk native quote-reply already notifies/mentions the original sender automatically).
	qGrpArgs, qGrpMethod, err := BuildDWSReplyArgs(domain.DingTalkReplyRequest{
		TargetMode:  "group",
		Target:      "OONA 开发沟通群",
		TargetID:    "cid5+wmyNPkJq5fnpwZnPrLLA==",
		Quote:       true,
		RefMsgID:    "msgA67aMOR2RWo1wRg+WFvlbA==",
		RefConvID:   "cid5+wmyNPkJq5fnpwZnPrLLA==",
		RefSenderID: "DbwUser1",
		Mentions:    []domain.DingTalkMention{{OpenDingTalkID: "DbwUser1", Name: "张新锋"}},
		Content:     "已修复并发布测试环境",
	})
	qGrpJoined := strings.Join(qGrpArgs, " ")
	if err != nil || qGrpMethod != "dws_group_reply" || !strings.Contains(qGrpJoined, "+messages-reply") ||
		!strings.Contains(qGrpJoined, "--message-id msgA67aMOR2RWo1wRg+WFvlbA==") ||
		!strings.Contains(qGrpJoined, "--group cid5+wmyNPkJq5fnpwZnPrLLA==") ||
		strings.Contains(qGrpJoined, "--at-open-dingtalk-ids") {
		t.Fatalf("unexpected group quote reply args (must omit --at-open-dingtalk-ids for quoted sender): method=%s args=%s err=%v", qGrpMethod, qGrpJoined, err)
	}

	// Verify Group Quote Reply when mentioning an EXTRA member beyond the quoted sender:
	// routes to `+messages-send` so real blue `@` mentions render instead of raw `<@id>` text (dws #1610).
	qExtraArgs, qExtraMethod, err := BuildDWSReplyArgs(domain.DingTalkReplyRequest{
		TargetMode:  "group",
		Target:      "OONA 开发沟通群",
		TargetID:    "cid5+wmyNPkJq5fnpwZnPrLLA==",
		Quote:       true,
		RefMsgID:    "msgA67aMOR2RWo1wRg+WFvlbA==",
		RefConvID:   "cid5+wmyNPkJq5fnpwZnPrLLA==",
		RefSenderID: "DbwUser1",
		Mentions: []domain.DingTalkMention{
			{OpenDingTalkID: "DbwUser1", Name: "张新锋"},
			{OpenDingTalkID: "DbwUser2", Name: "关建文"},
		},
		Content: "已修复请一起复验",
	})
	qExtraJoined := strings.Join(qExtraArgs, " ")
	if err != nil || qExtraMethod != "dws_group_at_send" || !strings.Contains(qExtraJoined, "+messages-send") ||
		!strings.Contains(qExtraJoined, "--at-open-dingtalk-ids DbwUser1,DbwUser2") ||
		!strings.Contains(qExtraJoined, "<@DbwUser1> <@DbwUser2> 已修复请一起复验") {
		t.Fatalf("unexpected group quote+extra-@ args: method=%s args=%s err=%v", qExtraMethod, qExtraJoined, err)
	}

	// Verify native DM Quote Reply (`+messages-reply --open-dingtalk-id`)
	qDMArgs, qDMMethod, err := BuildDWSReplyArgs(domain.DingTalkReplyRequest{
		TargetMode:  "dm",
		Target:      "Owen",
		TargetID:    "DbwOwen1",
		Quote:       true,
		RefMsgID:    "msg2YYYxfkGFMPi/nJuxcS6EA==",
		RefSenderID: "DbwOwen1",
		Content:     "线上数据来自 ES 聚合接口",
	})
	qDMJoined := strings.Join(qDMArgs, " ")
	if err != nil || qDMMethod != "dws_dm_reply" || !strings.Contains(qDMJoined, "+messages-reply") ||
		!strings.Contains(qDMJoined, "--message-id msg2YYYxfkGFMPi/nJuxcS6EA==") ||
		!strings.Contains(qDMJoined, "--open-dingtalk-id DbwOwen1") {
		t.Fatalf("unexpected dm quote reply args: method=%s args=%s err=%v", qDMMethod, qDMJoined, err)
	}

	// Verify Non-DingTalk Group + @mention auto-injects `<@openDingTalkId>` into `--text`
	atGrpArgs, atGrpMethod, err := BuildDWSReplyArgs(domain.DingTalkReplyRequest{
		TargetMode: "group",
		Target:     "OONA 开发沟通群",
		TargetID:   "cid5+wmyNPkJq5fnpwZnPrLLA==",
		Mentions:   []domain.DingTalkMention{{OpenDingTalkID: "DbwUser1", Name: "张新锋"}},
		Content:    "云效缺陷已处理完",
	})
	atGrpJoined := strings.Join(atGrpArgs, " ")
	if err != nil || atGrpMethod != "dws_group" || !strings.Contains(atGrpJoined, "+messages-send") ||
		!strings.Contains(atGrpJoined, "--at-open-dingtalk-ids DbwUser1") ||
		!strings.Contains(atGrpJoined, "<@DbwUser1> 云效缺陷已处理完") {
		t.Fatalf("unexpected non-quote group @mention args: method=%s args=%s err=%v", atGrpMethod, atGrpJoined, err)
	}

	// Verify Direct openDingTalkId DM (bypasses PAT contact search!)
	oidDMArgs, oidDMMethod, err := BuildDWSReplyArgs(domain.DingTalkReplyRequest{
		TargetMode: "dm",
		Target:     "Owen",
		TargetID:   "DbwOwen1",
		Content:    "已发测试环境",
	})
	oidDMJoined := strings.Join(oidDMArgs, " ")
	if err != nil || oidDMMethod != "dws_dm" || !strings.Contains(oidDMJoined, "+messages-send") ||
		!strings.Contains(oidDMJoined, "--open-dingtalk-id DbwOwen1") {
		t.Fatalf("unexpected openDingTalkId dm args: method=%s args=%s err=%v", oidDMMethod, oidDMJoined, err)
	}

	// Verify ParseDingTalkAnchor handles base64 slashes/plus/equals cleanly
	cid, mid := ParseDingTalkAnchor("会话锚点：dingtalk:cidLoUOAi2DIj/IDSaVRMr33lprohbaSdCqJqx4KQdwtWw=:msg2YYYxfkGFMPi/nJuxcS6EA==\n其他内容")
	if cid != "cidLoUOAi2DIj/IDSaVRMr33lprohbaSdCqJqx4KQdwtWw=" || mid != "msg2YYYxfkGFMPi/nJuxcS6EA==" {
		t.Fatalf("ParseDingTalkAnchor failed: cid=%q mid=%q", cid, mid)
	}

	// Verify StripMarkdownForDingTalk strips --- / ### meta-heading / **bold** / `code` cleanly
	mdSample := "排查结论略\n\n---\n\n### 可直接发群里的复测通知（纯文本）\n\n**社区服务** `422` 校验问题已修复并发布到测试环境：\n- [测试文档](file:///D:/doc.md)\n- [线上链接](https://example.com/a)"
	plain := StripMarkdownForDingTalk(mdSample)
	if strings.Contains(plain, "###") || strings.Contains(plain, "---") || strings.Contains(plain, "**") || strings.Contains(plain, "`") || strings.Contains(plain, "file:///") {
		t.Fatalf("StripMarkdownForDingTalk left markdown artifacts: %q", plain)
	}
	if !strings.Contains(plain, "社区服务 422 校验问题已修复") || !strings.Contains(plain, "• 线上链接 (https://example.com/a)") {
		t.Fatalf("StripMarkdownForDingTalk mangled content: %q", plain)
	}

	// Verify Markdown content routes to --markdown for non-quote group & DM sends
	mdGrpArgs, mdGrpMethod, err := BuildDWSReplyArgs(domain.DingTalkReplyRequest{
		TargetMode: "group",
		Target:     "OONA 开发沟通群",
		TargetID:   "cid5+wmyNPkJq5fnpwZnPrLLA==",
		Content:    "### 修复结论\n- **原因**：缓存未失效\n- 已发布测试环境",
	})
	mdGrpJoined := strings.Join(mdGrpArgs, " ")
	if err != nil || mdGrpMethod != "dws_group" || !strings.Contains(mdGrpJoined, "--markdown") || strings.Contains(mdGrpJoined, "--text") {
		t.Fatalf("expected --markdown for group markdown reply: method=%s args=%s err=%v", mdGrpMethod, mdGrpJoined, err)
	}

	mdDMArgs, mdDMMethod, err := BuildDWSReplyArgs(domain.DingTalkReplyRequest{
		TargetMode: "dm",
		Target:     "Owen",
		TargetID:   "DbwOwen1",
		Content:    "**已修复**，请看 `order-service` 日志",
	})
	mdDMJoined := strings.Join(mdDMArgs, " ")
	if err != nil || mdDMMethod != "dws_dm" || !strings.Contains(mdDMJoined, "--markdown") || !strings.Contains(mdDMJoined, "--open-dingtalk-id DbwOwen1") {
		t.Fatalf("expected --markdown for DM markdown reply: method=%s args=%s err=%v", mdDMMethod, mdDMJoined, err)
	}

	// Verify Quote reply strips Markdown markers since +messages-reply is plain-text only
	mdQuoteArgs, mdQuoteMethod, err := BuildDWSReplyArgs(domain.DingTalkReplyRequest{
		TargetMode:  "group",
		Target:      "OONA 开发沟通群",
		TargetID:    "cid5+wmyNPkJq5fnpwZnPrLLA==",
		Quote:       true,
		RefMsgID:    "msgA67aMOR2RWo1wRg+WFvlbA==",
		RefConvID:   "cid5+wmyNPkJq5fnpwZnPrLLA==",
		RefSenderID: "DbwUser1",
		Content:     "**社区服务** `422` 问题已修复",
	})
	mdQuoteJoined := strings.Join(mdQuoteArgs, " ")
	if err != nil || mdQuoteMethod != "dws_group_reply" || strings.Contains(mdQuoteJoined, "**") || strings.Contains(mdQuoteJoined, "`") {
		t.Fatalf("expected quote reply to strip markdown: method=%s args=%s err=%v", mdQuoteMethod, mdQuoteJoined, err)
	}

	// Verify BuildDWSAttachmentArgs for Group Image, Group File, DM Image, DM File & missing DM openDingTalkId
	grpImgArgs, grpImgMethod, err := BuildDWSAttachmentArgs(domain.DingTalkReplyRequest{
		TargetMode: "group",
		Target:     "研发群",
		TargetID:   "cidTestGroup123",
	}, "shot.png", true)
	grpImgJoined := strings.Join(grpImgArgs, " ")
	if err != nil || grpImgMethod != "dws_group_image" || !strings.Contains(grpImgJoined, "--group cidTestGroup123") || !strings.Contains(grpImgJoined, "--markdown ![shot](./shot.png)") {
		t.Fatalf("unexpected group image attachment args: method=%s args=%s err=%v", grpImgMethod, grpImgJoined, err)
	}

	grpFileArgs, grpFileMethod, err := BuildDWSAttachmentArgs(domain.DingTalkReplyRequest{
		TargetMode: "group",
		Target:     "研发群",
	}, "设计文档.pdf", false)
	grpFileJoined := strings.Join(grpFileArgs, " ")
	if err != nil || grpFileMethod != "dws_group_file" || !strings.Contains(grpFileJoined, "--chat-query 研发群") || !strings.Contains(grpFileJoined, "--msg-type file --file ./设计文档.pdf") {
		t.Fatalf("unexpected group file attachment args: method=%s args=%s err=%v", grpFileMethod, grpFileJoined, err)
	}

	dmFileArgs, dmFileMethod, err := BuildDWSAttachmentArgs(domain.DingTalkReplyRequest{
		TargetMode: "dm",
		Target:     "Owen",
		TargetID:   "DbwOwen1",
	}, "report.xlsx", false)
	dmFileJoined := strings.Join(dmFileArgs, " ")
	if err != nil || dmFileMethod != "dws_dm_file" || !strings.Contains(dmFileJoined, "--open-dingtalk-id DbwOwen1") || !strings.Contains(dmFileJoined, "--msg-type file --file ./report.xlsx") {
		t.Fatalf("unexpected dm file attachment args: method=%s args=%s err=%v", dmFileMethod, dmFileJoined, err)
	}

	if _, _, err := BuildDWSAttachmentArgs(domain.DingTalkReplyRequest{
		TargetMode: "dm",
		Target:     "Owen",
	}, "report.xlsx", false); err == nil {
		t.Fatalf("expected error when DM attachment lacks openDingTalkId")
	}

	if _, _, err := BuildDWSAttachmentArgs(domain.DingTalkReplyRequest{
		TargetMode: "group",
		TargetID:   "cidTestGroup123",
	}, "../escape.txt", false); err == nil {
		t.Fatalf("expected error on path traversal filename")
	}

	// Verify attachment-only SendDingTalkReply returns a clear error instead of empty-content error when dws is missing
	if _, err := SendDingTalkReply(context.Background(), cfg, domain.DingTalkReplyRequest{
		TargetMode:  "group",
		Target:      "测试群",
		Attachments: []domain.DingTalkReplyAttachment{{Name: "a.png", DataBase64: "iVBORw0KGgo=", IsImage: true}},
	}, nil); err == nil || strings.Contains(err.Error(), "不能同时为空") {
		t.Fatalf("expected dws-ready error for attachment-only send when dws missing, got: %v", err)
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
	enablePrivateMediaDownloadsForTest(t)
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
