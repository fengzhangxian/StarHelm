package sources

import (
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestCanonicalDingTalkMediaKeyUnifiesDualEncodings(t *testing.T) {
	pairs := [][2]string{
		{
			"$iwEcAqNwbmcDAQTRArMF0QKXBrBnUdBmWOi8HQrq9hclA6MAB9IJ4zahCAAJomltCgAL0gAAhC8",
			"@lQLPJxr6jRfUeFHNApfNArOwZ1HQZljovB0K6vYXJQOjAA",
		},
		{
			"$iwEcAqNwbmcDAQTRBy4F0QPRBrAOE6kZFAfNUwrmfI05Xa8AB9MAAAABbDEarwgACaJpbQoAC9IAAcQm",
			"@lQLPJwbVtzUypjnNA9HNBy6wDhOpGRQHzVMK5nyNOV2vAA",
		},
		{
			"$iwEdAqNqcGcDAQTRAk8F0QUABrDYKF7Wsz-taArd3eLZvkoAB9MAAAAAhwTaswgACaJpbQoAC9IAAVSH",
			"@lQDPKH5UB7goRvHNBQDNAk-w2Che1rM_rWgK3d3i2b5KAA",
		},
	}
	for _, p := range pairs {
		k1 := CanonicalDingTalkMediaKey(p[0])
		k2 := CanonicalDingTalkMediaKey(p[1])
		if !strings.HasPrefix(k1, "dtimg:") || k1 != k2 {
			t.Fatalf("expected canonical key match for %q vs %q, got %q vs %q", p[0], p[1], k1, k2)
		}
		refs := ExtractDingTalkMediaRefs("[图片消息](mediaId=" + p[0] + ") [图片消息](mediaId=" + p[1] + ")")
		if len(refs) != 1 {
			t.Fatalf("expected ExtractDingTalkMediaRefs to dedup dual pair to 1, got %d", len(refs))
		}
	}

	// MergeSourceMedia must merge $iw and @lQ entries for the same image into 1.
	merged := MergeSourceMedia(
		[]domain.SourceMedia{{ID: "dt_m_1", Kind: "image", RemoteID: pairs[0][0], LocalPath: "/tmp/a.png"}},
		[]domain.SourceMedia{{ID: "dt_m_2", Kind: "image", RemoteID: pairs[0][1]}},
	)
	if len(merged) != 1 {
		t.Fatalf("expected MergeSourceMedia to merge dual mediaIds into 1, got %d", len(merged))
	}
}

func TestEnforceDingTalkTriageGuardPreservesAtSelfAndBlocksUnrelatedOther(t *testing.T) {
	cfg := domain.DefaultSettings()
	cfg.DingTalkSelfAliases = []string{"冯彰显", "黄芥子"}

	// Regression for M1: @冯彰显 in a non-watch group must NOT be stripped before checking mentionsSelf!
	atSelfMsg := DingTalkEventMeta{
		CID:      "cidOrdinaryGroup",
		ConvName: "测试项目群",
		Sender:   "同事A",
		Text:     "@冯彰显(冯彰显(黄芥子)) 帮忙查一下线上报错",
	}
	dec := EnforceDingTalkTriageGuard(
		DingTalkTriageInput{EventKind: "group", Meta: atSelfMsg, SelfAliases: cfg.DingTalkSelfAliases},
		DingTalkTriageDecision{Action: "create", Title: "排查线上报错"},
		cfg,
	)
	if dec.Action != "create" {
		t.Fatalf("expected @self message in non-watch group to keep action=create, got %+v", dec)
	}

	// Unrelated @other message trying to pollute an existing task's progress must be blocked!
	unrelatedOther := DingTalkEventMeta{
		CID:      "cidOONA",
		ConvName: "OONA 开发沟通群",
		Sender:   "同事B",
		Text:     "@李立龙 帮忙排查下问卷统计持续超时的问题",
	}
	existing := []domain.Task{{
		ID:            "dt_release",
		Title:         "完成OONA生产发布并通知Protea",
		SourceChannel: "OONA 开发沟通群",
		Status:        domain.StatusInbox,
		UpdatedAt:     time.Now().UTC(),
	}}
	blockedProg := EnforceDingTalkTriageGuard(
		DingTalkTriageInput{EventKind: "group", Meta: unrelatedOther, ExistingTasks: existing, SelfAliases: cfg.DingTalkSelfAliases},
		DingTalkTriageDecision{Action: "progress", TargetTaskID: "dt_release", ProgressNote: "【进展】排查问卷统计超时"},
		cfg,
	)
	if blockedProg.Action != "skip" {
		t.Fatalf("expected unrelated @other progress on dt_release to be blocked, got %+v", blockedProg)
	}
}

func TestIsDingTalkProgressRelevantBlocksRealUnrelatedHijacks(t *testing.T) {
	now := time.Now().UTC()
	releaseTask := domain.Task{
		ID:            "dt_e6bcccc4",
		Title:         "完成OONA生产发布并通知Protea",
		Description:   "要做\n完成 v1.3 生产发布\n原话\n今晚发完生产通知下我\n上下文\n无关历史讨论 问卷统计超时",
		SourceChannel: "OONA 开发沟通群",
		Status:        domain.StatusInbox,
		UpdatedAt:     now,
	}
	unrelated := DingTalkEventMeta{
		CID:      "cidOONA",
		ConvName: "OONA 开发沟通群",
		Sender:   "关建文",
		Text:     "排查OONA生产环境问卷统计持续超时的原因，恢复统计查询并反馈",
	}
	if ok, score := IsDingTalkProgressRelevant(releaseTask, unrelated, false); ok {
		t.Fatalf("expected unrelated questionnaire timeout NOT to be relevant to production release (score=%.2f)", score)
	}

	apiMonitorTask := domain.Task{
		ID:            "tsk_d09c2698",
		Title:         "核查今早生产接口监控（merge 与产品预览低成功率）",
		Description:   "要做\n核查 merge 和产品预览接口低成功率原因",
		SourceChannel: "iot-pro监控告警群",
		Status:        domain.StatusInbox,
		UpdatedAt:     now,
	}
	dbAlert := DingTalkEventMeta{
		CID:      "cidAlert",
		ConvName: "iot-pro监控告警群",
		Sender:   "杨伦凯",
		Text:     "核实 iot-pro-min-mysql 内存压力，评估翻倍方案并协调扩容",
	}
	if ok, score := IsDingTalkProgressRelevant(apiMonitorTask, dbAlert, false); ok {
		t.Fatalf("expected MySQL memory alert NOT to be relevant to merge/preview API monitor task (score=%.2f)", score)
	}

	// Genuine follow-up on the same task MUST still be accepted!
	realFollowUp := DingTalkEventMeta{
		CID:      "cidAlert",
		ConvName: "iot-pro监控告警群",
		Sender:   "杨伦凯",
		Text:     "merge 接口的低成功率已经恢复到 99% 了，产品预览也在恢复",
	}
	if ok, score := IsDingTalkProgressRelevant(apiMonitorTask, realFollowUp, false); !ok {
		t.Fatalf("expected genuine merge/preview follow-up to be relevant (score=%.2f)", score)
	}

	// Conflicting explicit issue key guard & closure cue helper
	if !HasConflictingDingTalkIssueKey(releaseTask, DingTalkEventMeta{Text: "WTFP-9999 已修复"}) {
		t.Fatalf("expected conflicting explicit issue key WTFP-9999 to be detected")
	}
	if HasConflictingDingTalkIssueKey(releaseTask, DingTalkEventMeta{Text: "可以发版了，没什么问题"}) {
		t.Fatalf("expected reply without issue key not to conflict")
	}
	if !HasDingTalkClosureCue("@欧阳文 可以发版了") || !HasDingTalkClosureCue("这个让运营定，技术侧不再自行决定") {
		t.Fatalf("expected clear closure wording to be recognized by HasDingTalkClosureCue")
	}
}

func TestPickFirstFromScopesPrefersSpecificInnerKey(t *testing.T) {
	outer := map[string]any{"id": "envelope-1", "type": "event"}
	inner := map[string]any{"messageId": "msgReal999", "msgType": "picture"}
	if got := pickFirstFromScopes([]map[string]any{outer, inner}, "messageId", "msgId", "id"); got != "msgReal999" {
		t.Fatalf("expected inner messageId to win over outer id, got %q", got)
	}
}

func TestFallbackDingTalkTriageDoesNotPolluteUnrelatedDMTask(t *testing.T) {
	dec := fallbackDingTalkTriage(DingTalkTriageInput{
		EventKind: "direct",
		Meta:      DingTalkEventMeta{CID: "cidOwen", Sender: "Owen", Text: "帮我看下账号登录界面报 500 怎么回事？"},
		ExistingTasks: []domain.Task{{
			ID:     "dt_db_cfg",
			Title:  "确认推荐算法数据库配置",
			Status: domain.StatusInbox,
		}},
	})
	if dec.Action != "create" {
		t.Fatalf("expected unrelated actionable DM to create new todo instead of polluting unrelated task, got %+v", dec)
	}
}

func TestStripDingTalkMediaTokensAndBodyDedup(t *testing.T) {
	iwID := "$iwEcAqNwbmcDAQTRArMF0QKXBrBnUdBmWOi8HQrq9hclA6MAB9IJ4zahCAAJomltCgAL0gAAhC8"
	lqID := "@lQLPJxr6jRfUeFHNApfNArOwZ1HQZljovB0K6vYXJQOjAA"

	// 1. StripDingTalkMediaTokens strips LLM-copied media tokens already present in dropCanonKeys
	drop := map[string]bool{CanonicalDingTalkMediaKey(lqID): true}
	note := "【进展】已核查 [图片消息](mediaId=" + iwID + ") 正在修复"
	got := StripDingTalkMediaTokens(note, drop)
	if strings.Contains(got, "mediaId=") || !strings.Contains(got, "已核查") || !strings.Contains(got, "正在修复") {
		t.Fatalf("expected already-known $iw image token to be stripped cleanly, got %q", got)
	}

	// 2. CleanDingTalkTextLinks collapses dual $iw + @lQ tokens in the same text to a single token
	rawDual := "看下报错 [图片消息](mediaId=" + iwID + ") [图片消息](mediaId=" + lqID + ")"
	cleaned := CleanDingTalkTextLinks(rawDual)
	if cnt := strings.Count(cleaned, "mediaId="); cnt != 1 {
		t.Fatalf("expected CleanDingTalkTextLinks to collapse dual tokens to 1, got %d: %q", cnt, cleaned)
	}

	// 3. FormatDingTalkTaskBodyWithContext strips image already in 原话 from 上下文
	meta := DingTalkEventMeta{
		CID:       "cid1",
		MsgID:     "msg2",
		ConvName:  "OONA 开发沟通群",
		Sender:    "同事A",
		CreatedAt: "2026-12-10 14:20:00",
		Text:      "排查一下 [图片消息](mediaId=" + iwID + ")",
	}
	burst := []DingTalkEventMeta{
		{CID: "cid1", MsgID: "msg1", Sender: "同事A", Text: "前面发的图 [图片消息](mediaId=" + lqID + ")"},
	}
	body := FormatDingTalkTaskBodyWithContext(meta, DingTalkTriageDecision{TodoSummary: "排查报错"}, burst)
	if cnt := strings.Count(body, "mediaId="); cnt != 1 {
		t.Fatalf("expected FormatDingTalkTaskBodyWithContext to emit image once across 原话+上下文, got %d:\n%s", cnt, body)
	}
}

func TestNormalizeDingTalkDueAtAndHistoricalPromptHint(t *testing.T) {
	oldTime := time.Date(2026, 12, 8, 10, 30, 0, 0, time.Local)
	if got := NormalizeDingTalkDueAt("", oldTime); got != "2026-12-08 23:59" {
		t.Fatalf("expected empty due to anchor to original message date 2026-12-08 23:59, got %q", got)
	}
	if got := NormalizeDingTalkDueAt("今日", oldTime); got != "2026-12-08 23:59" {
		t.Fatalf("expected relative 今日 due to anchor to original message date, got %q", got)
	}
	if got := NormalizeDingTalkDueAt("2026-12-15 18:00", oldTime); got != "2026-12-15 18:00" {
		t.Fatalf("expected explicit due date to be preserved, got %q", got)
	}

	// Prompt must include historical catch-up warning when message is >= 6h old
	prompt := BuildDingTalkTriagePrompt(DingTalkTriageInput{
		EventKind: "direct",
		Meta: DingTalkEventMeta{
			CID:       "cid1",
			Sender:    "Owen",
			CreatedAt: time.Now().Add(-36 * time.Hour).Format("2006-01-02 15:04:05"),
			Text:      "帮忙看下这个问题",
		},
	})
	if !strings.Contains(prompt, "【历史补拉提示】") {
		t.Fatalf("expected historical catch-up hint in prompt for 36h-old message")
	}
}

func TestShouldAcceptActiveGroupExemptFromIgnoreKeywords(t *testing.T) {
	cfg := domain.DefaultSettings()
	cfg.DingTalkActiveDays = []int{1, 2, 3, 4, 5, 6, 7}
	cfg.DingTalkStartTime = "00:00"
	cfg.DingTalkEndTime = "24:00"
	cfg.DingTalkIgnoreKeywords = []string{"监控", "告警", "通知"}
	activeCIDs := map[string]bool{
		"name:iot-pro监控告警群": true,
	}
	meta := DingTalkEventMeta{
		CID:      "cidAlertNew",
		ConvName: "iot-pro监控告警群",
		Sender:   "杨伦凯",
		Text:     "这个数据库表优化进度怎么样了？",
	}
	if _, ok := ShouldAcceptDingTalkEvent("group", meta, cfg, activeCIDs, false, time.Now()); !ok {
		t.Fatalf("expected group with active todo by name to be exempt from ConvName ignore keywords")
	}
}

func TestDingTalkNoteSimilarityDetectsRephrasesWithoutFalsePositives(t *testing.T) {
	a := "【进展】测试环境 OONA 数据迁移脚本排查中，已确认部分表字段不一致"
	b := "【进展】OONA 测试环境数据迁移排查中，字段不一致问题正在定位"
	if sim := DingTalkNoteSimilarity(a, b); sim < 0.58 {
		t.Fatalf("expected near-duplicate rephrase similarity >= 0.58, got %.3f", sim)
	}
	c := "【进展】刚修复上线，已发版验证通过"
	if sim := DingTalkNoteSimilarity(a, c); sim >= 0.58 {
		t.Fatalf("expected distinct progress update similarity < 0.58, got %.3f", sim)
	}
}

func TestBuildDingTalkTriagePromptIncludesImagesAndDMSchemeRule(t *testing.T) {
	prompt := BuildDingTalkTriagePrompt(DingTalkTriageInput{
		EventKind: "direct",
		Meta: DingTalkEventMeta{
			CID:       "cid-owen",
			Sender:    "Owen",
			Text:      "[图片消息](mediaId=@lQLPJv_pHF80jm3NAofNBlqwiWqRu04QoyQK8SRhTKJBAA)冯工，这个需求跟碧琳确认了一下\n活动界面走随机本地下发",
			CreatedAt: "2026-12-16 17:05:19",
		},
		SelfAliases: []string{"冯彰显", "黄芥子"},
		ImagePaths:  []string{`C:\tmp\img1.png`, `C:\tmp\img2.png`},
	})
	if !strings.Contains(prompt, "【触发消息附图") || !strings.Contains(prompt, `C:\tmp\img1.png`) || !strings.Contains(prompt, "read_file") {
		t.Fatalf("expected prompt to include downloaded image paths and read instructions, got:\n%s", prompt)
	}
	if !strings.Contains(prompt, "需求/方案同步与征求确认") {
		t.Fatalf("expected prompt to include DM requirement/scheme sync guidance")
	}
	if !IsActionableDMFallback("冯工，这个需求跟碧琳确认了一下", false) {
		t.Fatalf("expected DM requirement confirmation message to be actionable in fallback")
	}
	if !IsActionableDMFallback("我理解活动界面应该不涉及对后续用户操作及用户习惯的影响，直接本地下发就好了", false) {
		t.Fatalf("expected DM delivery proposal message to be actionable in fallback")
	}
	for _, noise := range []string{"OK", "好的收到", "我知道哈，我先看看", "没事"} {
		if IsActionableDMFallback(noise, false) {
			t.Fatalf("expected casual DM %q NOT to trigger fallback todo", noise)
		}
	}
}
