package sources

import (
	"context"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestExtractLatestAgentReplyDraftIgnoresEarlierTurnsAndStopsAtNextHeading(t *testing.T) {
	liveScreen := strings.Join([]string{
		"> 排查下保存失败的问题",
		"● Called 5 tool(s)",
		"### 可直接发给 @张三 的沟通草稿",
		"│ 张三你好，这是第一轮的早期旧草稿，不应该被带出来。",
		"",
		"> 帮我构造一个测试环境，顺便给我一段发给 App 的回复",
		"● Called 12 tool(s)",
		"已在测试环境构造完成。",
		"### 可直接发给 App 的回复",
		"│ 测试环境已经帮你构造好了，seq 从 1 调成了 2。",
		"│ 你现在直接保存就会触发 409 seq_conflict，随时喊我。",
		"",
		"### 收到他回复后的直接拍板标准",
		"1. 如果 1.4.0 自动回退全量保存则通过。",
		"How's the CLI experience so far? Help us improve:",
		"[1] Good [2] Fine [3] Bad [0] Skip",
	}, "\n")

	task := &domain.Task{
		ID:         "tsk_smart_1",
		Title:      "排查 OONA iPad 作品无法保存",
		Summary:    "### 可直接发给 @张三 的沟通草稿\n> 张三你好，这是旧摘要里的旧草稿。",
		LiveScreen: liveScreen,
	}

	res := ExtractLatestAgentReplyDraft(task)
	if res.Source != "reply_block" {
		t.Fatalf("expected source=reply_block, got %q", res.Source)
	}
	if !strings.Contains(res.Draft, "测试环境已经帮你构造好了") {
		t.Fatalf("expected latest turn draft, got %q", res.Draft)
	}
	if strings.Contains(res.Draft, "早期旧草稿") || strings.Contains(res.Draft, "直接拍板标准") || strings.Contains(res.Draft, "How's the CLI") {
		t.Fatalf("draft leaked early turn or trailing section: %q", res.Draft)
	}
	// Generic "App" must NOT be mistaken for a person name!
	if len(res.PersonHints) != 0 {
		t.Fatalf("expected generic word 'App' not to produce PersonHints, got %v", res.PersonHints)
	}
}

func TestExtractLatestAgentReplyDraftDetectsPersonAndDM(t *testing.T) {
	task := &domain.Task{
		ID:      "tsk_smart_2",
		Title:   "沟通 1.4.0 降级方案",
		Summary: "前面是排查过程。\n\n### 可直接发给 `@陈念鹏` 的沟通草稿（未发送）\n> `@陈念鹏` 线上 1.4.0+696 的保存失败已经定位到了，麻烦确认下。\n\n### 收到他回复后的拍板标准\n- 确认后直接发布",
	}

	res := ExtractLatestAgentReplyDraft(task)
	if res.Source != "reply_block" {
		t.Fatalf("expected reply_block, got %q", res.Source)
	}
	if len(res.PersonHints) == 0 || res.PersonHints[0] != "陈念鹏" {
		t.Fatalf("expected PersonHints=[陈念鹏], got %v", res.PersonHints)
	}
	if strings.Contains(res.Draft, "拍板标准") {
		t.Fatalf("trailing section leaked into draft: %q", res.Draft)
	}
}

func TestExtractLatestAgentReplyDraftDoesNotSplitOnMarkdownBlockquote(t *testing.T) {
	liveScreen := strings.Join([]string{
		"❯ 帮我整理一段发给陈念鹏的沟通草稿",
		"● Called 3 tool(s)",
		"### 可直接发给 @陈念鹏 的沟通草稿",
		"",
		"> @陈念鹏 线上 1.4.0 保存失败已定位，麻烦确认下客户端降级逻辑。",
		">",
		"> 另外同步排查一下草稿恢复后的 seq 校验。",
		"",
		"### 收到他回复后的直接拍板标准",
		"1. 等确认后再在群里回复大家",
		"2. 晚上 8 点发版",
	}, "\n")

	task := &domain.Task{
		ID:         "tsk_blockquote_split",
		Title:      "排查保存失败",
		LiveScreen: liveScreen,
	}
	res := ExtractLatestAgentReplyDraft(task)
	if res.Source != "reply_block" {
		t.Fatalf("expected source=reply_block, got %q (draft=%q)", res.Source, res.Draft)
	}
	if !strings.Contains(res.Draft, "线上 1.4.0 保存失败已定位") || !strings.Contains(res.Draft, "seq 校验") {
		t.Fatalf("blockquote draft was amputated: %q", res.Draft)
	}
	if strings.Contains(res.Draft, "拍板标准") || strings.Contains(res.Draft, "晚上 8 点发版") {
		t.Fatalf("trailing numbered list leaked or overwrote draft: %q", res.Draft)
	}
	if len(res.PersonHints) == 0 || res.PersonHints[0] != "陈念鹏" {
		t.Fatalf("expected PersonHints=[陈念鹏], got %v", res.PersonHints)
	}
}

func TestExtractLatestAgentReplyDraftShortTurn2DoesNotResurrectTurn1Summary(t *testing.T) {
	task := &domain.Task{
		ID:         "tsk_short_turn2",
		Title:      "二轮确认",
		Summary:    "### 可直接发给 @张三 的沟通草稿\n> 第一轮旧草稿，不应该复活。",
		LiveScreen: "❯ 确认下能不能直接发版\n已确认，可以直接发版。",
	}
	res := ExtractLatestAgentReplyDraft(task)
	if strings.Contains(res.Draft, "第一轮旧草稿") {
		t.Fatalf("short turn-2 resurrected turn-1 summary: %q", res.Draft)
	}
	if !strings.Contains(res.Draft, "已确认，可以直接发版") {
		t.Fatalf("expected short turn-2 reply, got %q", res.Draft)
	}
}

func TestIsPlausiblePersonNameHandlesEnglishAndHanWithQun(t *testing.T) {
	for _, good := range []string{"陈念鹏", "张群", "王立群", "Alice", "Kevin"} {
		if !isPlausiblePersonName(good) {
			t.Fatalf("expected %q to be plausible person name", good)
		}
	}
	for _, bad := range []string{"App", "产品经理", "OONA研发群", "群里", "Override", "API"} {
		if isPlausiblePersonName(bad) {
			t.Fatalf("expected %q NOT to be plausible person name", bad)
		}
	}
}

func TestResolveDingTalkReplyContextAutoFillsDMFromSeededPeople(t *testing.T) {
	t.Cleanup(ResetKnownDingTalkPeopleForTest)
	SeedKnownDingTalkPeople([]domain.DingTalkPersonOption{
		{OpenDingTalkID: "oid_test_lzx_001", Name: "林知夏", DisplayName: "林知夏", GroupName: "OONA研发群"},
	})

	task := &domain.Task{
		ID:      "tsk_smart_dm",
		Source:  domain.SourceLocal,
		Title:   "确认 1.4.0 降级逻辑",
		Summary: "### 可直接发给 @林知夏 的沟通草稿\n> @林知夏 麻烦看下客户端 GET /works/sync-capabilities 降级逻辑。",
	}

	cfg := domain.AppSettings{DWSPath: "/nonexistent/dws-binary"}
	got, err := ResolveDingTalkReplyContext(context.Background(), cfg, task)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.TargetMode != "dm" || got.TargetName != "林知夏" || got.TargetID != "oid_test_lzx_001" {
		t.Fatalf("expected auto-filled DM to 林知夏 (oid_test_lzx_001), got mode=%q name=%q id=%q", got.TargetMode, got.TargetName, got.TargetID)
	}
	if !strings.Contains(got.SuggestedDraft, "降级逻辑") {
		t.Fatalf("expected SuggestedDraft to contain reply body, got %q", got.SuggestedDraft)
	}
	if got.DraftRevision == "" || got.TargetReason == "" {
		t.Fatalf("expected DraftRevision and TargetReason to be populated, got rev=%q reason=%q", got.DraftRevision, got.TargetReason)
	}
}

func TestResolveDingTalkReplyContextAutoFillsPluralMentionsInGroup(t *testing.T) {
	t.Cleanup(ResetKnownDingTalkPeopleForTest)
	SeedKnownDingTalkPeople([]domain.DingTalkPersonOption{
		{OpenDingTalkID: "oid_test_lzx_001", Name: "林知夏", DisplayName: "林知夏", GroupName: "OONA问题反馈群"},
		{OpenDingTalkID: "oid_test_zmy_002", Name: "周明远", DisplayName: "周明远", GroupName: "OONA问题反馈群"},
	})

	task := &domain.Task{
		ID:               "tsk_smart_grp_mentions",
		Source:           domain.SourceDingTalkDida,
		DingTalkConvType: "group",
		SourceChannel:    "OONA问题反馈群",
		SourceRequester:  "林知夏",
		Title:            "群内同步复测",
		Summary:          "### 可直接发群里的通知\n> @林知夏 @周明远 测试环境已经同步完成，请两位复测。",
	}

	cfg := domain.AppSettings{DWSPath: "/nonexistent/dws-binary"}
	got, err := ResolveDingTalkReplyContext(context.Background(), cfg, task)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.TargetMode != "group" || got.TargetName != "OONA问题反馈群" {
		t.Fatalf("expected group OONA问题反馈群, got mode=%q name=%q", got.TargetMode, got.TargetName)
	}
	if len(got.DefaultMentions) < 2 {
		t.Fatalf("expected >=2 default mentions, got %+v", got.DefaultMentions)
	}
}

func TestResolveDingTalkReplyContextIgnoresSuggestedLinkedContext(t *testing.T) {
	now := time.Now()
	task := &domain.Task{
		ID:     "tsk_linked_suggested",
		Source: domain.SourceYunxiao,
		Title:  "修复保存 409",
		LinkedContexts: []domain.LinkedContext{
			{
				ID:        "lc_suggested",
				Kind:      "dingtalk",
				State:     "suggested",
				CID:       "cidWrongGroup==",
				MsgID:     "msg_wrong_123",
				Channel:   "误关联群",
				Author:    "路人甲",
				UpdatedAt: now,
			},
		},
		Summary: "已修复。",
	}
	cfg := domain.AppSettings{DWSPath: "/nonexistent/dws-binary"}
	got, err := ResolveDingTalkReplyContext(context.Background(), cfg, task)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.SourceMode != "none" || got.CanQuote || got.TargetID == "cidWrongGroup==" {
		t.Fatalf("suggested linked context must NOT auto-route or enable quote, got %+v", got)
	}
}

func TestStripMarkdownForDingTalkPreservesUserOutboundLines(t *testing.T) {
	msg := "**处理进展：**\n1. 已修复 409 冲突\n2. 群里回复大家确认：\n测试环境已就绪，请复测。"
	got := StripMarkdownForDingTalk(msg)
	if !strings.Contains(got, "已修复 409 冲突") || !strings.Contains(got, "测试环境已就绪") {
		t.Fatalf("StripMarkdownForDingTalk truncated user outbound reply: %q", got)
	}
}

func TestEnsureMentionPlaceholdersAvoidsSubstringCollisionAndHandlesAliases(t *testing.T) {
	mentions := []domain.DingTalkMention{
		{OpenDingTalkID: "oid_zs", Name: "张三"},
		{OpenDingTalkID: "oid_zsf", Name: "张三丰"},
		{OpenDingTalkID: "oid_alice", Name: "Alice"},
		{OpenDingTalkID: "oid_fzx", Name: "冯彰显 (黄芥子)"},
	}
	got := ensureMentionPlaceholders("@张三丰 @alice @黄芥子 请确认", mentions)
	if strings.Contains(got, "<@oid_zs>丰") {
		t.Fatalf("substring collision corrupted @张三丰: %q", got)
	}
	if !strings.Contains(got, "<@oid_zsf>") || !strings.Contains(got, "<@oid_alice>") || !strings.Contains(got, "<@oid_fzx>") {
		t.Fatalf("expected all 3 mentions replaced in-place, got %q", got)
	}
	if !strings.HasPrefix(got, "<@oid_zs> ") {
		t.Fatalf("expected unmatched @张三 prepended, got %q", got)
	}
}

func TestReplaceMentionLiteralInPlaceUnicodeCaseFoldSafe(t *testing.T) {
	// Turkish 'İ' (U+0130) expands from 2 bytes to 3 bytes under strings.ToLower; must never panic or corrupt UTF-8!
	got := ensureMentionPlaceholders("İ @alice 请看", []domain.DingTalkMention{
		{OpenDingTalkID: "oid_alice", Name: "Alice"},
	})
	if got != "İ <@oid_alice> 请看" {
		t.Fatalf("unexpected Unicode fold result: %q", got)
	}
}

func TestExtractLatestTurnAfterTUIBarQuoteDoesNotLeakTurn1(t *testing.T) {
	liveScreen := strings.Join([]string{
		"> 帮我拟一段发给张三的草稿",
		"● Called 2 tool(s)",
		"### 可直接发给 @张三 的沟通草稿",
		"│ 张三你好，第一轮旧草稿，绝对不能泄漏到第二轮。",
		"",
		"> 帮我再查一下线上日志",
		"● Called 2 tool(s)",
		"线上日志无异常，可以直接发版。",
	}, "\n")
	task := &domain.Task{ID: "tsk_turn2_no_block", LiveScreen: liveScreen}
	res := ExtractLatestAgentReplyDraft(task)
	if strings.Contains(res.Draft, "第一轮旧草稿") || strings.Contains(res.LatestTurn, "第一轮旧草稿") {
		t.Fatalf("turn 1 leaked into turn 2: draft=%q latestTurn=%q", res.Draft, res.LatestTurn)
	}
	if !strings.Contains(res.Draft, "线上日志无异常") {
		t.Fatalf("expected turn 2 content, got %q", res.Draft)
	}
}

func TestExtractExplicitReplyBlockNestedHeadingNonReplyGuardAndCodeFence(t *testing.T) {
	txt := strings.Join([]string{
		"## 钉钉回复草稿",
		"",
		"### 给 @陈念鹏 的私聊回复",
		"```bash",
		"# 验证接口",
		"curl -I https://example.com",
		"```",
		"",
		"### 收到群里回复后的拍板标准",
		"1. 确认无误后直接发布。",
	}, "\n")
	draft, hd, ok := extractExplicitReplyBlock(txt)
	if !ok {
		t.Fatalf("expected reply block extracted")
	}
	if !strings.Contains(hd, "陈念鹏") {
		t.Fatalf("expected nested heading picked, got %q", hd)
	}
	if !strings.Contains(draft, "curl -I https://example.com") {
		t.Fatalf("code fence body lost: %q", draft)
	}
	if strings.Contains(draft, "拍板标准") {
		t.Fatalf("non-reply heading overwrote draft: %q", draft)
	}
}

func TestAttachmentHashAndBOMSVGDetection(t *testing.T) {
	if !isSVGAttachment("issue#123.svg", "") {
		t.Fatalf("expected issue#123.svg detected as SVG")
	}
	if !IsDingTalkImageFile("screenshot#2.png", "") {
		t.Fatalf("expected screenshot#2.png detected as raster image")
	}
	bomSVG := append([]byte{0xEF, 0xBB, 0xBF}, []byte("<!-- exported -->\n<svg width=\"10\"></svg>")...)
	if !looksLikeSVGBytes(bomSVG) {
		t.Fatalf("expected BOM + comment SVG detected")
	}
}

func TestExtractLatestTurnPreservesBlockquoteBeforeDurationFooter(t *testing.T) {
	liveScreen := strings.Join([]string{
		"❯ 帮我整理一段发给陈念鹏的沟通草稿",
		"● Called 3 tool(s)",
		"### 可直接发给 @陈念鹏 的沟通草稿",
		"",
		"> @陈念鹏 线上 1.4.0 保存失败已定位，麻烦确认下。",
		"> 另外同步排查一下 seq 校验。",
		"",
		"Baked for 42s",
	}, "\n")
	task := &domain.Task{ID: "tsk_baked_footer", LiveScreen: liveScreen}
	res := ExtractLatestAgentReplyDraft(task)
	if res.Source != "reply_block" || !strings.Contains(res.Draft, "seq 校验") {
		t.Fatalf("duration footer broke blockquote draft: source=%q draft=%q", res.Source, res.Draft)
	}
}

func TestExtractLatestTurnStepSupersededAndNestedBoldSubHeading(t *testing.T) {
	task := &domain.Task{
		ID:         "tsk_step_superseded",
		LiveScreen: "❯ 确认下能不能直接发版\n已确认，可以直接发版。",
		Steps: []domain.StepEvent{
			{Kind: "OUT", Raw: "### 可直接发给 @张三 的沟通草稿\n> 第一轮旧草稿，不应该复活。"},
		},
	}
	res := ExtractLatestAgentReplyDraft(task)
	if strings.Contains(res.Draft, "第一轮旧草稿") {
		t.Fatalf("stale OUT step resurrected turn-1 draft: %q", res.Draft)
	}

	nested := "## 钉钉回复草稿\n\n**私聊回复 @陈念鹏：**\n> @陈念鹏 线上 1.4.0 保存失败已定位，麻烦确认下。\n\n**群内回复：**\n> 大家，测试环境已就绪，请复测。"
	draft, hd, ok := extractExplicitReplyBlock(nested)
	if !ok || !strings.Contains(hd, "群内回复") || !strings.Contains(draft, "测试环境已就绪") || strings.Contains(draft, "**私聊回复") {
		t.Fatalf("nested bold sub-heading was swallowed: hd=%q draft=%q", hd, draft)
	}
}

func TestResolveDingTalkReplyContextIgnoresDtlogAndSyntheticSourceRef(t *testing.T) {
	now := time.Now()
	task := &domain.Task{
		ID:     "tsk_dtlog_lc",
		Source: domain.SourceLocal,
		LinkedContexts: []domain.LinkedContext{
			{
				ID:        "lc_dtlog",
				Kind:      "dingtalk",
				State:     "confirmed",
				Channel:   "OONA群",
				SourceRef: "dtlog:2026-12-26T10:00:00Z:OONA群:摘要",
				UpdatedAt: now,
			},
		},
		Summary: "已处理。",
	}
	cfg := domain.AppSettings{DWSPath: "/nonexistent/dws-binary"}
	got, err := ResolveDingTalkReplyContext(context.Background(), cfg, task)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.RefConvID == "dtlog" || got.CanQuote {
		t.Fatalf("dtlog SourceRef must not produce bogus cid or CanQuote=true: %+v", got)
	}
}

func TestEnsureMentionPlaceholdersAllowsChineseAdjacentMentions(t *testing.T) {
	got1 := ensureMentionPlaceholders("请@陈念鹏 确认一下", []domain.DingTalkMention{
		{OpenDingTalkID: "oid_cnp", Name: "陈念鹏"},
	})
	if got1 != "请<@oid_cnp> 确认一下" {
		t.Fatalf("expected inline replacement after Chinese char, got %q", got1)
	}
	got2 := ensureMentionPlaceholders("@Alice请看", []domain.DingTalkMention{
		{OpenDingTalkID: "oid_alice", Name: "Alice"},
	})
	if got2 != "<@oid_alice>请看" {
		t.Fatalf("expected inline replacement before Chinese char, got %q", got2)
	}
}

func TestFullwidthParenNameTokensAndMentionReplacement(t *testing.T) {
	p := matchPersonByName([]domain.DingTalkPersonOption{
		{OpenDingTalkID: "oid_fzx", Name: "冯彰显（黄芥子）"},
	}, "黄芥子")
	if p == nil || p.OpenDingTalkID != "oid_fzx" {
		t.Fatalf("expected fullwidth paren inner nick matched, got %+v", p)
	}
	got := ensureMentionPlaceholders("@黄芥子 请确认", []domain.DingTalkMention{
		{OpenDingTalkID: "oid_fzx", Name: "冯彰显（黄芥子）"},
	})
	if got != "<@oid_fzx> 请确认" {
		t.Fatalf("expected fullwidth paren nick replaced in-place, got %q", got)
	}
}

func TestRound4PromptAtFileInlineRepliesAndURLSourceRef(t *testing.T) {
	liveScreen := strings.Join([]string{
		"> 排查下保存失败",
		"● Called 2 tool(s)",
		"### 可直接发给 @张三 的沟通草稿",
		"│ 张三你好，这是第一轮旧草稿。",
		"",
		"> @internal/foo.go 帮我看下这里有没有并发问题",
		"● Read 1 file",
		"看了下这里没有并发问题，可以直接合入。",
	}, "\n")
	res := ExtractLatestAgentReplyDraft(&domain.Task{ID: "tsk_at_file_prompt", LiveScreen: liveScreen})
	if strings.Contains(res.Draft, "第一轮旧草稿") || !strings.Contains(res.Draft, "没有并发问题") {
		t.Fatalf("expected turn-2 prompt starting with @file to split cleanly, got %q", res.Draft)
	}

	inlineNested := "## 钉钉回复草稿\n\n- **私聊回复**：@陈念鹏 线上 1.4.0 已定位，麻烦确认下。\n- **群内回复**：大家，测试环境已就绪，请复测。"
	draft, hd, ok := extractExplicitReplyBlock(inlineNested)
	if !ok || !strings.Contains(hd, "群内回复") || strings.Contains(draft, "陈念鹏") || !strings.Contains(draft, "测试环境已就绪") {
		t.Fatalf("nested inline replies mangled: hd=%q draft=%q", hd, draft)
	}

	urlTask := &domain.Task{
		ID:     "tsk_url_lc",
		Source: domain.SourceLocal,
		LinkedContexts: []domain.LinkedContext{
			{
				ID:        "lc_url",
				Kind:      "dingtalk",
				State:     "confirmed",
				Channel:   "OONA群",
				SourceRef: "https://alidocs.dingtalk.com/i/nodes/abc",
				UpdatedAt: time.Now(),
			},
		},
		Summary: "已处理。",
	}
	got, err := ResolveDingTalkReplyContext(context.Background(), domain.AppSettings{DWSPath: "/nonexistent/dws-binary"}, urlTask)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.RefMsgID != "" || got.CanQuote {
		t.Fatalf("URL SourceRef must not produce RefMsgID or CanQuote=true: %+v", got)
	}
}

func TestResolveDingTalkReplyContextUsesConfirmedLinkedContext(t *testing.T) {
	now := time.Now()
	task := &domain.Task{
		ID:     "tsk_linked_dt",
		Source: domain.SourceYunxiao,
		Title:  "修复保存 409",
		LinkedContexts: []domain.LinkedContext{
			{
				ID:        "lc_1",
				Kind:      "dingtalk",
				State:     "confirmed",
				CID:       "cidGroupXYZ==",
				MsgID:     "msg_real_123",
				Channel:   "OONA问题反馈群",
				Author:    "欧阳文",
				Detail:    "iPad 保存报 409 了",
				UpdatedAt: now,
			},
		},
		Summary: "已修复并部署到测试环境。",
	}

	cfg := domain.AppSettings{DWSPath: "/nonexistent/dws-binary"}
	got, err := ResolveDingTalkReplyContext(context.Background(), cfg, task)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got.SourceMode != "group" || got.TargetMode != "group" || got.TargetName != "OONA问题反馈群" || got.TargetID != "cidGroupXYZ==" {
		t.Fatalf("expected linked DingTalk group resolved, got %+v", got)
	}
	if !got.CanQuote || got.RefMsgID != "msg_real_123" {
		t.Fatalf("expected CanQuote=true with RefMsgID=msg_real_123, got canQuote=%v refMsgID=%q", got.CanQuote, got.RefMsgID)
	}
}

func TestEnsureMentionPlaceholdersAvoidsDuplicateAtName(t *testing.T) {
	mentions := []domain.DingTalkMention{
		{OpenDingTalkID: "oid_cnp_001", Name: "陈念鹏"},
		{OpenDingTalkID: "oid_oyw_002", Name: "欧阳文"},
	}
	got := ensureMentionPlaceholders("@陈念鹏 麻烦确认下接口", mentions)
	if !strings.Contains(got, "<@oid_cnp_001>") || strings.Contains(got, "@陈念鹏") {
		t.Fatalf("expected literal @陈念鹏 replaced in-place with <@oid_cnp_001>, got %q", got)
	}
	if !strings.HasPrefix(got, "<@oid_oyw_002> ") {
		t.Fatalf("expected missing mention <@oid_oyw_002> prepended, got %q", got)
	}
}
