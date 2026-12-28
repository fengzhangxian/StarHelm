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

func TestExtractLatestTurnSkipsStarHelmAdoptionStripsBoxChromeAndIntermediateTools(t *testing.T) {
	// Mirrors real production screen from tsk_9d01370a (external session adopted by StarHelm + Gemini CLI bottom box)
	adoptedScreen := strings.Join([]string{
		"> 为什么没有推荐算法服务的问题",
		"● Called 110 tool(s) (read_file×35, call_mcp_tool×62)",
		"",
		"现已补查全部生产实证并完整更新进复盘报告，推荐算法服务当日实际暴露了 5 类问题。",
		"",
		"- 正式文档：[oona-1.4.0复盘报告.md](file:///D:/赢他科技/文档/工作报告/oona-1.4.0复盘报告.md)",
		"- 笔记镜像：[oona-1.4.0复盘报告.md](file:///D:/笔记/赢他/文档/工作报告/oona-1.4.0复盘报告.md)",
		"",
		"> 当前会话交给星舵管理。",
		"● Called 2 tool(s) (read_file, call_mcp_tool)",
		"",
		"当前会话已交由星舵纳管：",
		"",
		"- **任务**：`OONA 1.4.0 生产发版与性能问题复盘报告`（`tsk_9d01370a`）",
		"- **状态**：待验收（`review`），已挂载当前 Orca 实时终端与对话记录，支持在星舵桌面端/手机端直接查看进展、继续追问或验收",
		"      • 正式文档：文档/工作报告/oona-1.4.0复盘报告.md",
		"      • 笔记镜像：D:/笔记/赢他/文档/工作报告/oona-1.4.0复盘报告.md",
		"────────────────────────────────────────────────────────────────────────────────",
		">",
		"────────────────────────────────────────────────────────────────────────────────",
		"? for shortcuts                                      auto · Gemini Neon · high",
		" 🤖 Gemini Neon (High)                              💾 596.1K/1.0M (56.8%) ",
	}, "\n")

	res := ExtractLatestAgentReplyDraft(&domain.Task{
		ID:         "tsk_9d01370a",
		Summary:    "当前会话已交由星舵纳管：\n- 任务：OONA 1.4.0",
		LiveScreen: adoptedScreen,
	})
	if strings.Contains(res.Draft, "星舵纳管") || strings.Contains(res.Draft, "────") || strings.Contains(res.Draft, "笔记镜像") || strings.Contains(res.Draft, "Gemini Neon") {
		t.Fatalf("draft leaked housekeeping/TUI box/note mirror: %q", res.Draft)
	}
	if !strings.Contains(res.Draft, "推荐算法服务当日实际暴露了 5 类问题") {
		t.Fatalf("expected substantive previous turn picked, got %q", res.Draft)
	}

	// Mirrors real multi-tool-wave screen from dt_70d1f1dfaa1d96a9
	multiToolScreen := strings.Join([]string{
		"> 开始发布生产",
		"● Called 4 tool(s) (update_steps, run_command×2)",
		"正在读取阶段 4 部署日志并发布生产 Apollo 阶段一配置，等待执行结果。",
		"● Called 1 tool(s) (schedule)",
		"等待阶段 5 合并回 main 完成。",
		"● Called 5 tool(s) (call_mcp_tool, run_command×3)",
		"",
		"`bffoona` 生产发布与阶段一止血已全部完成，线上 4 个生产 Pod 已生效，且已完成回合 `main` 与分支清理。",
		"- 详细配置见：[配置变更指南.md](file:///D:/赢他科技/文档/配置变更指南.md)（已同步至 [笔记副本](file:///D:/笔记/赢他/配置变更指南.md)）。",
		"────────────────────────────────────────────────────────────────────────────────",
		">",
		"────────────────────────────────────────────────────────────────────────────────",
		"? for shortcuts",
	}, "\n")

	res2 := ExtractLatestAgentReplyDraft(&domain.Task{
		ID:         "dt_70d1f1dfaa1d96a9",
		LiveScreen: multiToolScreen,
	})
	if strings.Contains(res2.Draft, "正在读取阶段 4") || strings.Contains(res2.Draft, "等待阶段 5") || strings.Contains(res2.Draft, "────") || strings.Contains(res2.Draft, "笔记副本") {
		t.Fatalf("multi-tool screen leaked intermediate progress or TUI chrome: %q", res2.Draft)
	}
	if !strings.Contains(res2.Draft, "生产发布与阶段一止血已全部完成") {
		t.Fatalf("expected post-last-tool final output, got %q", res2.Draft)
	}

	// Mirrors dt_6d656a4abd24c1d9 where last turn is auto-injected source-sync acknowledgement
	syncAckScreen := strings.Join([]string{
		"> 可以，你优化下",
		"● Called 3 tool(s) (write_file, read_file, run_command)",
		"已将第 1 页的「三个痛点」和「四个前提」合并为「核心痛点与四个前提」，避免口头汇报重复。",
		"",
		"> 【来源更新同步】钉钉有新进展（冯彰显）：已提醒吴旭、郭慧杰完成标注。",
		"已收到同步进展：目前已提醒吴旭、郭慧杰完成标注。当前文档暂无需修改。",
		"────────────────────────────────────────────────────────────────────────────────",
		">",
		"────────────────────────────────────────────────────────────────────────────────",
	}, "\n")
	res3 := ExtractLatestAgentReplyDraft(&domain.Task{
		ID:         "dt_6d656a4abd24c1d9",
		LiveScreen: syncAckScreen,
	})
	if strings.Contains(res3.Draft, "已收到同步进展") || !strings.Contains(res3.Draft, "核心痛点与四个前提") {
		t.Fatalf("expected source-sync ack skipped in favor of substantive turn, got %q", res3.Draft)
	}
}

func TestMarkdownTableConversionDeliveryTailStripAndAutoPolishSuggestion(t *testing.T) {
	screen := strings.Join([]string{
		"> 为什么没有推荐算法服务的问题",
		"● Called 12 tool(s)",
		"之前版本只核查了流水线，现已补查全部生产实证，推荐算法服务暴露了 2 类问题：",
		"",
		"| 问题 | 归属 | 核实到的核心事实 |",
		"| --- | --- | --- |",
		"| **1. 放量后退化** | **历史遗留**<br>（欧阳文） | 12/24 `/feed` 成功率降至 97.15% |",
		"| **2. 触发 OOM** | **1.4.0 新引入**<br>（张新锋） | 20:35 Pod 触发 OOMKilled |",
		"",
		"报告已更新并完成目录锚点、时间线升序与双端 SHA-256 一致性校验（`7fada4c4`）：",
		"- 正式文档：[oona-1.4.0复盘报告.md](file:///D:/赢他科技/文档/oona-1.4.0复盘报告.md)",
		"- 笔记镜像：[oona-1.4.0复盘报告.md](file:///D:/笔记/赢他/oona-1.4.0复盘报告.md)",
	}, "\n")

	res := ExtractLatestAgentReplyDraft(&domain.Task{
		ID:         "tsk_table_test",
		Title:      "OONA 1.4.0 生产发版与性能问题复盘报告",
		LiveScreen: screen,
	})
	if strings.Contains(res.Draft, "| ---") || strings.Contains(res.Draft, "<br>") {
		t.Fatalf("Markdown table or <br> leaked into DingTalk draft: %q", res.Draft)
	}
	if strings.Contains(res.Draft, "SHA-256") || strings.Contains(res.Draft, "正式文档") || strings.Contains(res.Draft, "笔记镜像") {
		t.Fatalf("internal delivery tail leaked into DingTalk draft: %q", res.Draft)
	}
	if !strings.Contains(res.Draft, "1. 放量后退化") || !strings.Contains(res.Draft, "欧阳文") {
		t.Fatalf("table content lost during conversion: %q", res.Draft)
	}
	if !res.SuggestAutoPolish {
		t.Fatalf("expected SuggestAutoPolish=true for table/report turn")
	}

	// Explicit reply block must NOT trigger SuggestAutoPolish
	explicitRes := ExtractLatestAgentReplyDraft(&domain.Task{
		ID:      "tsk_explicit_no_autopolish",
		Summary: "### 可直接发给 @陈念鹏 的沟通草稿\n> @陈念鹏 线上问题已修复，麻烦复测确认。",
	})
	if explicitRes.SuggestAutoPolish {
		t.Fatalf("explicit reply_block should NOT trigger SuggestAutoPolish")
	}
}

func TestInferSuggestedDingTalkTargetsMatchesTitleAndMentionedPeopleExcludingSelf(t *testing.T) {
	cfg := domain.AppSettings{DingTalkSelfAliases: []string{"冯彰显", "黄芥子"}}
	task := &domain.Task{
		ID:    "tsk_sugs",
		Title: "OONA 1.4.0 生产发版与性能问题复盘报告",
	}
	extracted := AgentReplyDraftExtraction{
		Draft: "复盘结论：欧阳文负责跟进 /feed 降级，张新锋负责跟进 OOM 修复，冯彰显负责汇总。",
	}
	dir := domain.DingTalkDirectory{
		Groups: []domain.DingTalkGroupOption{
			{ID: "cid_oona", Name: "OONA 开发沟通群", MemberCount: 24},
			{ID: "cid_hr", Name: "行政通知群", MemberCount: 80},
			{ID: "cid_sys", Name: "工作通知:OONA", MemberCount: 2},
		},
		People: []domain.DingTalkPersonOption{
			{OpenDingTalkID: "oid_oyw", Name: "欧阳文", GroupName: "OONA 开发沟通群"},
			{OpenDingTalkID: "oid_zxf", Name: "张新锋", GroupName: "OONA 开发沟通群"},
			{OpenDingTalkID: "oid_fzx", Name: "冯彰显", GroupName: "OONA 开发沟通群"},
		},
	}
	sugs := inferSuggestedDingTalkTargets(cfg, task, extracted, dir, dir.People)
	if len(sugs) < 3 {
		t.Fatalf("expected >=3 suggested targets, got %+v", sugs)
	}
	if sugs[0].Mode != "group" || sugs[0].ID != "cid_oona" {
		t.Fatalf("expected OONA 开发沟通群 ranked first, got %+v", sugs[0])
	}
	for _, s := range sugs {
		if s.Name == "冯彰显" {
			t.Fatalf("self alias must not appear in SuggestedTargets: %+v", sugs)
		}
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

func TestResolveDingTalkReplyContextPrefersFedLinkedContextOverOldAnchor(t *testing.T) {
	oldDir, oldKnown := dtDirCache, dtKnownPeople
	t.Cleanup(func() {
		dtDirMu.Lock()
		dtDirCache = oldDir
		dtKnownPeople = oldKnown
		dtDirMu.Unlock()
	})
	dtDirMu.Lock()
	dtDirCache = domain.DingTalkDirectory{
		Groups: []domain.DingTalkGroupOption{
			{ID: "cidOonaGrp==", Name: "OONA 开发沟通群", MemberCount: 18},
		},
		People: []domain.DingTalkPersonOption{
			{OpenDingTalkID: "oid_protea", Name: "李婷婷", Nick: "Protea", DisplayName: "李婷婷", GroupName: "OONA 开发沟通群"},
			{OpenDingTalkID: "oid_wjj", Name: "伍娟娟", DisplayName: "伍娟娟", GroupName: "OONA 开发沟通群"},
			{OpenDingTalkID: "oid_self", Name: "冯彰显", Nick: "黄芥子", DisplayName: "冯彰显(黄芥子)", GroupName: "OONA 开发沟通群"},
		},
	}
	dtKnownPeople = nil
	dtDirMu.Unlock()

	now := time.Now().UTC()
	fedAt := now.Add(-1 * time.Minute)
	task := &domain.Task{
		ID:               "dt_multi_round",
		Source:           domain.SourceDingTalkDida,
		Title:            "排查 OONA iPad 作品无法保存的影响范围",
		SourceChannel:    "OONA 开发沟通群",
		SourceRequester:  "Protea",
		DingTalkConvType: "group",
		DingTalkSenderID: "oid_protea",
		DingTalkAnchor:   "dingtalk:cidOonaGrp==:msg_old_protea",
		Description:      "原话\n@冯彰显 看下是个例还是大面积\n\ndingtalk:cidOonaGrp==:msg_old_protea",
		Fields: []domain.TaskField{
			{Key: "原话", Value: "@冯彰显 看下是个例还是大面积"},
		},
		LinkedContexts: []domain.LinkedContext{
			{
				ID:         "lc_self",
				Kind:       "dingtalk",
				State:      "confirmed",
				CID:        "cidOonaGrp==",
				MsgID:      "msg_self_1502",
				Channel:    "OONA 开发沟通群",
				Author:     "冯彰显(黄芥子)",
				Detail:     "【进展】确认强杀重启 App 无法恢复。",
				OccurredAt: "12-26 15:02",
				UpdatedAt:  now.Add(-20 * time.Hour),
			},
			{
				ID:           "lc_wjj_1226",
				Kind:         "dingtalk",
				State:        "confirmed",
				CID:          "cidOonaGrp==",
				MsgID:        "msg_wjj_1226",
				Channel:      "OONA 开发沟通群",
				Author:       "伍娟娟",
				Detail:       "【进展】伍娟娟已完成 Android、iOS 和 iPad 复测，均未发现保存失败，待确认是否直接发版并观察线上数据。",
				OccurredAt:   "12-26 20:35",
				UpdatedAt:    now.Add(-15 * time.Hour),
				FedToAgentAt: &fedAt,
			},
			{
				ID:         "lc_wjj_1227",
				Kind:       "dingtalk",
				State:      "confirmed",
				CID:        "cidOonaGrp==",
				MsgID:      "msg_wjj_1227",
				Channel:    "OONA 开发沟通群",
				Author:     "伍娟娟",
				Detail:     "【进展】伍娟娟已完成 V1.4.1 三端回归，请继续关注线上保存失败数据。",
				OccurredAt: "12-27 13:26",
				UpdatedAt:  now.Add(-2 * time.Hour),
			},
		},
		Steps: []domain.StepEvent{
			{
				Kind:  "USER",
				Title: "【新增关联上下文 · 请结合以下最新信息继续处理】\n- [钉钉] · OONA 开发沟通群 · 伍娟娟 (12-26 20:35)\n  内容：【进展】伍娟娟已完成 Android、iOS 和 iPad 复测，均未发现保存失败，待确认是否直接发版并观察线上数据。",
			},
			{
				Kind:  "OUT",
				Title: "已结合伍娟娟 12-26 20:35 的三端复测通过记录，复查了最新生产线上数据：\n\n### 核心结论\n- 1.4.1+698 保存成功率 97.86%，增量协议错误全部为 0。\n- 当前无需改动生产配置或发版，继续观察即可。",
			},
		},
	}

	cfg := domain.AppSettings{
		DWSPath:             "/nonexistent/dws-binary",
		DingTalkSelfAliases: []string{"冯彰显", "黄芥子"},
	}
	got, err := ResolveDingTalkReplyContext(context.Background(), cfg, task)
	if err != nil {
		t.Fatalf("ResolveDingTalkReplyContext error: %v", err)
	}
	if !got.CanQuote || got.RefMsgID != "msg_wjj_1226" {
		t.Fatalf("expected active quote to switch to fed linked message msg_wjj_1226, got canQuote=%v refMsgID=%q", got.CanQuote, got.RefMsgID)
	}
	if got.RefSenderName != "伍娟娟" {
		t.Fatalf("expected RefSenderName=伍娟娟, got %q", got.RefSenderName)
	}
	if !strings.Contains(got.RefText, "待确认是否直接发版") || strings.Contains(got.RefText, "个例还是大面积") {
		t.Fatalf("expected RefText from 伍娟娟 follow-up, got %q", got.RefText)
	}
	if len(got.DefaultMentions) == 0 || got.DefaultMentions[0].OpenDingTalkID != "oid_wjj" {
		t.Fatalf("expected DefaultMentions to @伍娟娟 (oid_wjj), got %+v", got.DefaultMentions)
	}
	if len(got.QuoteCandidates) != 3 {
		t.Fatalf("expected 3 quote candidates (fed + newer + original, excluding self), got %d: %+v", len(got.QuoteCandidates), got.QuoteCandidates)
	}
	for _, c := range got.QuoteCandidates {
		if c.MsgID == "msg_self_1502" {
			t.Fatalf("self-authored linked context must not appear in QuoteCandidates: %+v", got.QuoteCandidates)
		}
	}
}

func TestBuildPolishPromptPrioritizesActiveFollowUpOverOldTaskDescription(t *testing.T) {
	task := &domain.Task{
		ID:              "dt_multi_round_polish",
		Source:          domain.SourceDingTalkDida,
		Title:           "排查 OONA iPad 作品无法保存的影响范围",
		SourceChannel:   "OONA 开发沟通群",
		SourceRequester: "Protea",
		DingTalkAnchor:  "dingtalk:cidOonaGrp==:msg_old_protea",
		Description:     "原话\n@冯彰显 看下是个例还是大面积",
		Summary:         "当前无需改动生产配置或发版，1.4.1+698 保存成功率 97.86%，增量错误全部为 0。",
	}
	prompt := buildPolishPrompt(domain.AppSettings{}, task, domain.PolishReplyRequest{
		TaskID:        task.ID,
		Draft:         task.Summary,
		Style:         "my_voice",
		Target:        "OONA 开发沟通群",
		RefMsgID:      "msg_wjj_1226",
		RefSenderName: "伍娟娟",
		RefText:       "伍娟娟已完成 Android、iOS 和 iPad 复测，均未发现保存失败，待确认是否直接发版并观察线上数据。",
		Mentions:      []string{"伍娟娟"},
	}, "我的口吻", "像本人自然沟通")

	if !strings.Contains(prompt, "【本次正在直接回复的最新消息（请正面回应此消息）】") {
		t.Fatalf("expected active reply section in prompt")
	}
	if !strings.Contains(prompt, "伍娟娟") || !strings.Contains(prompt, "待确认是否直接发版") {
		t.Fatalf("expected 伍娟娟 follow-up text in prompt, got:\n%s", prompt)
	}
	if strings.Contains(prompt, "看下是个例还是大面积") {
		t.Fatalf("old task description must not pollute prompt when newer active reply RefText is present:\n%s", prompt)
	}
	if !strings.Contains(prompt, "【群内已自动挂载的 @对象】伍娟娟") {
		t.Fatalf("expected auto-mounted @mentions hint in prompt")
	}
}

func TestExtractLatestAgentReplyDraftSkipsInProgressSpinnerAndTips(t *testing.T) {
	liveScreen := strings.Join([]string{
		"> 请复查 1.4.0 复盘报告并对齐数据",
		"已完成复查：1.4.0 网关 5xx 占比修正为 0.017%，实质异常为 47 次，全量目录与时间线校验通过。",
		"",
		"> 再次审查，确认内容没有问题",
		"⣿ Editing files...",
		"  └ Tip: You can switch conversations with /resume.",
		"────────────────────────────────────────",
		">",
		"────────────────────────────────────────",
		"esc to cancel   auto · Gemini Neon · high",
	}, "\n")

	got := ExtractLatestAgentReplyDraft(&domain.Task{
		ID:         "tsk_spinner_test",
		Title:      "OONA 1.4.0 生产发版与性能问题复盘报告",
		LiveScreen: liveScreen,
	})
	if strings.Contains(got.Draft, "Editing files") || strings.Contains(got.Draft, "Tip:") || strings.Contains(got.Draft, "/resume") {
		t.Fatalf("transient spinner/tip lines must be stripped from Draft, got %q", got.Draft)
	}
	if !strings.Contains(got.Draft, "0.017%") || !strings.Contains(got.Draft, "47 次") {
		t.Fatalf("expected fallback to previous completed turn output, got %q", got.Draft)
	}

	// Also verify pure loading spinner screen yields empty liveTail and falls back to task.Summary
	got2 := ExtractLatestAgentReplyDraft(&domain.Task{
		ID:         "tsk_loading_only",
		Title:      "复盘报告",
		LiveScreen: "> 再次审查\n⣟ Loading...\n  └ Tip: Press /help for commands.\n",
		Summary:    "报告已核对完毕，核心指标与线上数据一致。",
	})
	if strings.Contains(got2.Draft, "Loading") || strings.Contains(got2.Draft, "Tip:") {
		t.Fatalf("loading spinner leaked into Draft: %q", got2.Draft)
	}
	if !strings.Contains(got2.Draft, "报告已核对完毕") {
		t.Fatalf("expected fallback to Summary when live screen only has loading spinner, got %q", got2.Draft)
	}
}

func TestExtractLatestAgentReplyDraftNeverScrapesLiveScreenMidTurnOrOverStructuredSteps(t *testing.T) {
	// 1. Mid-turn running task with arbitrary/unknown TUI chrome (compaction banner, collapsed actions, future CLI strings):
	//    must NEVER scrape LiveScreen when structured Summary / prior OUT exists.
	runningTask := &domain.Task{
		ID:     "tsk_running_compact",
		Status: domain.StatusRunning,
		Title:  "OONA 1.4.0 生产发版与性能问题复盘报告",
		Summary: "已完成逐项复核，共定位并修正 6 处数据精度与时效性问题，实质异常为 47 次。",
		Steps: []domain.StepEvent{
			{Kind: "USER", Title: "再次审查，确认内容没有问题"},
			{Kind: "TOOL", Title: "● Ran (python verify.py)"},
		},
		LiveScreen: strings.Join([]string{
			"> 再次审查，确认内容没有问题",
			"________________________________________",
			"Conversation compacted",
			"________________________________________",
			"… 2 more actions (1 edit, 1 command) …",
			"Some brand-new future CLI v99 transient status widget",
		}, "\n"),
	}
	gotRunning := ExtractLatestAgentReplyDraft(runningTask)
	if strings.Contains(gotRunning.Draft, "Conversation compacted") || strings.Contains(gotRunning.Draft, "more actions") || strings.Contains(gotRunning.Draft, "brand-new future CLI") {
		t.Fatalf("mid-turn task must never leak LiveScreen TUI text, got %q", gotRunning.Draft)
	}
	if !strings.Contains(gotRunning.Draft, "6 处数据精度") {
		t.Fatalf("expected clean structured Summary for mid-turn task, got %q", gotRunning.Draft)
	}

	// 2. Completed task with structured USER -> OUT in Steps must use the parsed OUT step directly
	//    instead of scraping raw LiveScreen chrome.
	reviewTask := &domain.Task{
		ID:     "tsk_review_structured",
		Status: domain.StatusReview,
		Title:  "线上数据复查",
		Steps: []domain.StepEvent{
			{Kind: "USER", Title: "结合复测结果再看下线上数据"},
			{Kind: "TOOL", Title: "● Called dbx_query"},
			{Kind: "OUT", Title: "1.4.1 保存成功率 97.86%，增量错误为 0，当前无需发版或改配置。"},
		},
		LiveScreen: "> 结合复测结果再看下线上数据\n────────\nConversation compacted\n────────\n… 5 more actions (3 reads, 2 tools) …\n",
	}
	gotReview := ExtractLatestAgentReplyDraft(reviewTask)
	if strings.Contains(gotReview.Draft, "Conversation compacted") || strings.Contains(gotReview.Draft, "more actions") {
		t.Fatalf("structured review task must not leak LiveScreen noise, got %q", gotReview.Draft)
	}
	if !strings.Contains(gotReview.Draft, "97.86%") {
		t.Fatalf("expected structured OUT step content, got %q", gotReview.Draft)
	}
}

func TestCleanPolishedOutputExpandsFlattenedInlineNumberedList(t *testing.T) {
	flat := "复盘报告复核完了，数据和口径都对上了。1. 内存统一按 MiB/1024 换算，白天 4.45-4.66 GiB，摘要里改成 6 分钟内 OOM。2. 12-24 夜莺告警共 60 次，和摘要一致。3. release/prod 回 main 还差 community 和 apigw 两个仓，看下什么时候补。"
	got := cleanPolishedOutput(flat)
	lines := strings.Split(got, "\n")
	if len(lines) < 4 {
		t.Fatalf("expected flattened numbered list expanded into readable paragraphs/lines, got %q", got)
	}
	if lines[0] != "复盘报告复核完了，数据和口径都对上了。" {
		t.Fatalf("expected clean lead-in line, got %q", lines[0])
	}
	if !strings.HasPrefix(lines[2], "1. 内存统一") || !strings.HasPrefix(lines[3], "2. 12-24 夜莺告警") || !strings.HasPrefix(lines[4], "3. release/prod") {
		t.Fatalf("expected each numbered item on its own line, got:\n%s", got)
	}
	// Starts directly with "1. " at col 0 + inline "2. "
	direct := "1. 内存按 MiB/1024 换算后口径一致。2. release/prod 回 main 还差两个仓，晚点补齐。"
	gotDirect := cleanPolishedOutput(direct)
	directLines := strings.Split(gotDirect, "\n")
	if len(directLines) != 2 || !strings.HasPrefix(directLines[0], "1. 内存") || !strings.HasPrefix(directLines[1], "2. release/prod") {
		t.Fatalf("expected col-0 inline numbered list expanded, got %q", gotDirect)
	}
	// Version numbers like 1.4.1 / 2.0 must NOT be falsely split
	normal := "1.4.1 已经上架了，保存成功率 97.86%，比 1.4.0 稳定很多，服务端配置先不动。"
	if cleanPolishedOutput(normal) != normal {
		t.Fatalf("normal sentence with version numbers was altered: %q", cleanPolishedOutput(normal))
	}
}
