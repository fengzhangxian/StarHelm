package sources

import (
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestExtractIssueKeysFiltersTechnicalTokens(t *testing.T) {
	keys := ExtractIssueKeys("请核查 WTFP-2041 和 oona-88 的 UTF-8 / SHA-256 / HTTP-2 / ISO-8601 编码问题，重复 WTFP-2041")
	if len(keys) != 2 || keys[0] != "WTFP-2041" || keys[1] != "OONA-88" {
		t.Fatalf("unexpected issue keys: %v", keys)
	}
}

func TestMatchDingTalkToActiveTasksCrossSourceAndCrossConv(t *testing.T) {
	now := time.Now().UTC()
	tasks := []domain.Task{
		{
			ID:          "yx_1",
			Source:      domain.SourceYunxiao,
			SourceLabel: "WTFP-2041",
			Title:       "[OONA] 相似款连刷特征同步接口超时排查",
			Description: "排查 similarity_feature_sync 在高频请求下的超时问题",
			Status:      domain.StatusRunning,
			UpdatedAt:   now,
		},
		{
			ID:             "dt_orig",
			Source:         domain.SourceDingTalkDida,
			DingTalkAnchor: "dingtalk:cid_group_A:msg_orig",
			SourceChannel:  "OONA 开发沟通群",
			Title:          "核对 OONA 推荐埋点曝光归因口径",
			Description:    "检查 feed_exposure_attribution 曝光归因口径与看板数据差异",
			Status:         domain.StatusReview,
			UpdatedAt:      now,
		},
		{
			ID:        "done_1",
			Source:    domain.SourceYunxiao,
			Title:     "WTFP-2041 已完成的历史单",
			Status:    domain.StatusDone,
			UpdatedAt: now,
		},
	}

	// 1. Explicit serial mention in DingTalk -> high-confidence confirmed match on Yunxiao task (skips done task)
	m1 := MatchDingTalkToActiveTasks(tasks, DingTalkEventMeta{
		CID:      "cid_group_B",
		ConvName: "产品沟通群",
		MsgID:    "msg_101",
		Sender:   "张三",
		Text:     "WTFP-2041 这个接口产品确认了，超时阈值改到 3s 就行",
	})
	if len(m1) != 1 || m1[0].TaskID != "yx_1" || m1[0].State != "confirmed" || m1[0].MatchType != "issue_key" {
		t.Fatalf("expected confirmed issue_key match on yx_1, got %+v", m1)
	}

	// 2. Semantic cross-conversation mention in another group -> suggested match on dt_orig
	m2 := MatchDingTalkToActiveTasks(tasks, DingTalkEventMeta{
		CID:      "cid_dm_pm",
		ConvName: "单聊",
		MsgID:    "msg_102",
		Sender:   "李四",
		Text:     "关于 feed_exposure_attribution 曝光归因口径，运营那边刚发了新的对比表",
	})
	if len(m2) != 1 || m2[0].TaskID != "dt_orig" || m2[0].State != "suggested" || m2[0].MatchType != "semantic" {
		t.Fatalf("expected suggested semantic match on dt_orig, got %+v", m2)
	}

	// 3. Same-conversation DingTalk task without cross-source issue key is left to primary same-CID triage
	m3 := MatchDingTalkToActiveTasks(tasks, DingTalkEventMeta{
		CID:      "cid_group_A",
		ConvName: "OONA 开发沟通群",
		MsgID:    "msg_103",
		Sender:   "王五",
		Text:     "feed_exposure_attribution 曝光归因口径已补充到表里",
	})
	if len(m3) != 0 {
		t.Fatalf("expected same-conv DingTalk task to be skipped by cross-correlator, got %+v", m3)
	}

	// 4. Unrelated chatter must produce 0 matches
	m4 := MatchDingTalkToActiveTasks(tasks, DingTalkEventMeta{
		CID:      "cid_group_B",
		ConvName: "产品沟通群",
		MsgID:    "msg_104",
		Sender:   "赵六",
		Text:     "今天中午大家一起点外卖吗？",
	})
	if len(m4) != 0 {
		t.Fatalf("expected 0 matches for unrelated chatter, got %+v", m4)
	}
}

func TestMatchYunxiaoToActiveTasksAndUpsertDismissGuard(t *testing.T) {
	now := time.Now().UTC()
	dtTask := domain.Task{
		ID:          "dt_1",
		Source:      domain.SourceDingTalkDida,
		Title:       "跟进 WTFP-2088 推送链路日志缺失问题",
		Description: "检查 push_center traceId 透传与 WTFP-2088 修复进度",
		Status:      domain.StatusRunning,
		UpdatedAt:   now,
	}
	localTask := domain.Task{
		ID:          "loc_1",
		Source:      domain.SourceLocal,
		Title:       "修复 download_visit 归因渠道字段统计偏差",
		Description: "核对 bffoona_download_visit 渠道归因和自然安装统计",
		Status:      domain.StatusReview,
		UpdatedAt:   now,
	}
	incoming1 := domain.Task{
		ID:          "yx_2088",
		ExternalID:  "ext_2088",
		Source:      domain.SourceYunxiao,
		SourceLabel: "WTFP-2088",
		Title:       "Push Center 推送链路 traceId 透传补全",
		Status:      domain.StatusInbox,
	}
	res1 := MatchYunxiaoToActiveTasks([]domain.Task{dtTask, localTask}, incoming1)
	if len(res1) != 1 || res1[0].TaskID != "dt_1" || res1[0].State != "confirmed" || res1[0].IssueKey != "WTFP-2088" {
		t.Fatalf("expected confirmed Yunxiao serial match on dt_1, got %+v", res1)
	}

	incoming2 := domain.Task{
		ID:          "yx_2099",
		ExternalID:  "ext_2099",
		Source:      domain.SourceYunxiao,
		SourceLabel: "WTFP-2099",
		Title:       "bffoona_download_visit 渠道归因与自然安装统计口径修复",
		Status:      domain.StatusInbox,
	}
	res2 := MatchYunxiaoToActiveTasks([]domain.Task{dtTask, localTask}, incoming2)
	if len(res2) != 1 || res2[0].TaskID != "loc_1" || res2[0].State != "suggested" {
		t.Fatalf("expected suggested semantic Yunxiao match on loc_1, got %+v", res2)
	}

	// Dismiss guard: once dismissed, automatic suggestion never resurrects it, while manual confirm does.
	added, _ := UpsertLinkedContext(&localTask, domain.LinkedContext{
		Kind:      "yunxiao",
		State:     "dismissed",
		SourceRef: "WTFP-2099",
		Title:     incoming2.Title,
	})
	if !added {
		t.Fatalf("expected dismissed entry to be inserted")
	}
	if len(MatchYunxiaoToActiveTasks([]domain.Task{localTask}, incoming2)) != 0 {
		t.Fatalf("expected dismissed Yunxiao suggestion not to re-match")
	}
	_, updatedAuto := UpsertLinkedContext(&localTask, domain.LinkedContext{
		Kind:      "yunxiao",
		State:     "suggested",
		MatchType: "semantic",
		SourceRef: "WTFP-2099",
		Title:     incoming2.Title,
	})
	if updatedAuto || localTask.LinkedContexts[0].State != "dismissed" {
		t.Fatalf("expected auto upsert not to resurrect dismissed context")
	}
	_, updatedManual := UpsertLinkedContext(&localTask, domain.LinkedContext{
		Kind:      "yunxiao",
		State:     "confirmed",
		MatchType: "manual",
		SourceRef: "WTFP-2099",
		Title:     incoming2.Title,
	})
	if !updatedManual || localTask.LinkedContexts[0].State != "confirmed" {
		t.Fatalf("expected manual confirm to restore dismissed context")
	}
}
