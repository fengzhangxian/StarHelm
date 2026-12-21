package sources

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"starhelm/internal/desktop"
	"starhelm/internal/domain"
)

func TestParseYunxiaoDevOpsPayloads_MROpenedAndPipelineRunning(t *testing.T) {
	mrJSON := `{
		"result": [
			{
				"localId": 41,
				"title": "unrelated change",
				"sourceBranch": "feat/other",
				"status": "CLOSED",
				"webUrl": "https://codeup.aliyun.com/org/repo/change/41"
			},
			{
				"localId": 42,
				"title": "feat(WTFP-123): fix recommendation tags",
				"sourceBranch": "feat/wtfp-123-tags",
				"status": "UNDER_REVIEW",
				"webUrl": "https://codeup.aliyun.com/org/repo/change/42"
			}
		]
	}`
	pipeListJSON := `{
		"pipelines": [
			{"id": 9001, "name": "oona-api-test-deploy", "url": "https://flow.aliyun.com/pipelines/9001/current"},
			{"id": 9002, "name": "billing-prod", "url": "https://flow.aliyun.com/pipelines/9002/current"}
		]
	}`
	latestRunJSON := `{
		"pipelineId": 9001,
		"pipelineRunId": 555,
		"pipelineName": "oona-api-test-deploy",
		"status": "RUNNING",
		"stages": [
			{
				"name": "测试环境部署",
				"stageInfo": {
					"jobs": [{"id": 11, "name": "deploy-test", "status": "RUNNING"}]
				}
			}
		]
	}`

	got := ParseYunxiaoDevOpsPayloads(YunxiaoDevOpsPayloads{
		OrgID:        "org-1",
		RepoName:     "oona-api",
		Branch:       "feat/wtfp-123-tags",
		TaskExternal: "WTFP-123",
		MRListRaw:    mrJSON,
		PipelineRaw:  pipeListJSON,
		LatestRunRaw: latestRunJSON,
	})

	if got.MRID != "42" || got.MRStatus != "opened" {
		t.Fatalf("unexpected MR parsed: id=%q status=%q title=%q", got.MRID, got.MRStatus, got.MRTitle)
	}
	if got.MRURL != "https://codeup.aliyun.com/org/repo/change/42" {
		t.Fatalf("unexpected MRURL: %q", got.MRURL)
	}
	if got.PipelineID != "9001" || got.PipelineStatus != "running" {
		t.Fatalf("unexpected pipeline parsed: id=%q status=%q", got.PipelineID, got.PipelineStatus)
	}
	if got.DeployEnv != "test" {
		t.Fatalf("expected deployEnv=test, got %q", got.DeployEnv)
	}
	if got.PipelineURL == "" {
		t.Fatalf("expected non-empty PipelineURL")
	}
}

func TestParseYunxiaoDevOpsPayloads_MRMergedAndPipelineFailedLogTail(t *testing.T) {
	mrJSON := `[
		{
			"id": "88",
			"title": "fix(OONA-77): avoid nil pointer",
			"source_branch": "bugfix/oona-77",
			"state": "MERGED",
			"web_url": "https://codeup.aliyun.com/org/oona/change/88"
		}
	]`
	latestRunJSON := `{
		"pipelineId": "3002",
		"pipelineRunId": "7788",
		"pipelineName": "oona-prod-release",
		"status": "FAIL",
		"stages": [
			{
				"name": "Build & Test",
				"stageInfo": {
					"jobs": [
						{"id": "job-ok", "name": "lint", "status": "SUCCESS"},
						{"id": "job-fail-9", "name": "go-test", "status": "FAIL"}
					]
				}
			}
		]
	}`

	var lines []string
	for i := 1; i <= 50; i++ {
		lines = append(lines, fmt.Sprintf("log-line-%02d", i))
	}
	rawLogJSON := fmt.Sprintf(`{"content": %q}`, strings.Join(lines, "\n")+"\n")

	got := ParseYunxiaoDevOpsPayloads(YunxiaoDevOpsPayloads{
		OrgID:        "org-1",
		RepoName:     "oona",
		Branch:       "other-branch",
		TaskExternal: "OONA-77",
		TaskSerial:   "OONA-77",
		MRListRaw:    mrJSON,
		LatestRunRaw: latestRunJSON,
		JobLogRaw:    rawLogJSON,
	})

	if got.MRID != "88" || got.MRStatus != "merged" {
		t.Fatalf("expected merged MR 88 via serial match, got id=%q status=%q", got.MRID, got.MRStatus)
	}
	if got.PipelineStatus != "fail" || got.DeployEnv != "prod" {
		t.Fatalf("expected fail/prod pipeline, got status=%q env=%q", got.PipelineStatus, got.DeployEnv)
	}
	tailLines := strings.Split(got.FailureLogTail, "\n")
	if len(tailLines) != 30 {
		t.Fatalf("expected FailureLogTail trimmed to 30 lines, got %d lines", len(tailLines))
	}
	if tailLines[0] != "log-line-21" || tailLines[29] != "log-line-50" {
		t.Fatalf("unexpected log tail bounds: first=%q last=%q", tailLines[0], tailLines[29])
	}
	if got.PipelineURL != "https://flow.aliyun.com/pipelines/3002/runs/7788" {
		t.Fatalf("unexpected synthesized PipelineURL: %q", got.PipelineURL)
	}
}

func TestFindMatchingActiveTaskForDingTalk(t *testing.T) {
	now := time.Now().UTC()

	dmTask := domain.Task{
		ID:               "task-dm-1",
		Status:           domain.StatusRunning,
		Title:            "排查 OONA 登录接口 RedisTimeout 超时异常",
		Description:      "用户反馈 OONA 美甲社区登录接口间歇性出现 RedisTimeout",
		DingTalkAnchor:   "dingtalk:cid-dm-alice:msg-dm-100",
		DingTalkConvType: "dm",
		DingTalkSenderID: "uid-alice",
		SourceChannel:    "Alice",
		SourceRequester:  "Alice",
		UpdatedAt:        now.Add(-2 * time.Hour),
	}

	groupTask := domain.Task{
		ID:               "task-grp-1",
		Status:           domain.StatusNeedsMe,
		Title:            "修复美甲订单退款回调验签失败 WTFP-305",
		Description:      "美甲订单在支付回调验签阶段失败，需要核对签名参数",
		DingTalkAnchor:   "dingtalk:cid-group-dev:msg-grp-200",
		DingTalkConvType: "group",
		DingTalkSenderID: "uid-bob",
		SourceChannel:    "赢他研发群",
		SourceRequester:  "Bob",
		UpdatedAt:        now.Add(-3 * time.Hour),
	}

	closedTask := domain.Task{
		ID:               "task-closed-1",
		Status:           domain.StatusDone,
		Title:            "修复美甲订单退款回调验签失败 WTFP-305",
		DingTalkAnchor:   "dingtalk:cid-group-dev:msg-grp-old",
		DingTalkConvType: "group",
		SourceChannel:    "赢他研发群",
		UpdatedAt:        now.Add(-1 * time.Hour),
	}

	tasks := []domain.Task{closedTask, dmTask, groupTask}

	// 1. Same DM follow-up merges
	t.Run("same DM follow-up merges", func(t *testing.T) {
		matched, score := FindMatchingActiveTaskForDingTalk(tasks, DingTalkEventMeta{
			CID:      "cid-dm-alice",
			ConvName: "Alice",
			Sender:   "Alice",
			SenderID: "uid-alice",
			Text:     "刚补充了登录接口的复现日志和截图，你再看下进度",
		})
		if matched == nil || matched.ID != "task-dm-1" || score < 0.38 {
			t.Fatalf("expected DM follow-up to merge into task-dm-1, got matched=%v score=%.3f", matched, score)
		}
	})

	// 2. Same group topic merges
	t.Run("same group topic merges", func(t *testing.T) {
		matched, score := FindMatchingActiveTaskForDingTalk(tasks, DingTalkEventMeta{
			CID:      "cid-group-dev",
			ConvName: "赢他研发群",
			Sender:   "Charlie",
			SenderID: "uid-charlie",
			Text:     "美甲订单退款回调验签失败的测试报文我整理好了",
		})
		if matched == nil || matched.ID != "task-grp-1" || score < 0.38 {
			t.Fatalf("expected same-group topic to merge into task-grp-1, got matched=%v score=%.3f", matched, score)
		}
	})

	// 3. Unrelated topic in same group does NOT false-merge (even same sender & recently active)
	t.Run("unrelated topic in same group does not false-merge", func(t *testing.T) {
		matched, score := FindMatchingActiveTaskForDingTalk(tasks, DingTalkEventMeta{
			CID:      "cid-group-dev",
			ConvName: "赢他研发群",
			Sender:   "Bob",
			SenderID: "uid-bob",
			Text:     "帮我看下财务发票导出 Excel 单元格换行错位的问题",
		})
		if matched != nil || score != 0 {
			t.Fatalf("expected NO merge for unrelated topic in same group, got id=%s score=%.3f", matched.ID, score)
		}
	})

	// 4. Quoted anchor / MsgID exact match = 1.0
	t.Run("quoted anchor exact match returns 1.0", func(t *testing.T) {
		matched, score := FindMatchingActiveTaskForDingTalk(tasks, DingTalkEventMeta{
			CID:        "cid-group-dev",
			ConvName:   "赢他研发群",
			Sender:     "David",
			QuotedText: "引用消息 dingtalk:cid-group-dev:msg-grp-200",
			Text:       "收到，已补测试账号",
		})
		if matched == nil || matched.ID != "task-grp-1" || score != 1.0 {
			t.Fatalf("expected exact anchor match task-grp-1 with score=1.0, got matched=%v score=%.3f", matched, score)
		}
	})

	// 5. Regression: shared @mention with nested parentheses, group product name ("OONA"), and stale LatestProgress
	// MUST NEVER turn an existing group task into a black hole that swallows unrelated new @me requests.
	t.Run("shared @mention, group name and LatestProgress do not hijack unrelated group tasks", func(t *testing.T) {
		oonaTask := domain.Task{
			ID:               "dt_d089e976",
			Status:           domain.StatusInbox,
			Title:            "拟定OONA作品图打分新方案",
			Description:      "钉钉 · OONA 开发沟通群\nProtea · 12-10 14:15\n\n要做\n与张新锋联合拟定打分方案、评分标准和验收方式。\n\n原话\n已有管理后台可以先上线，好看看已有生产数据的情况。@张新锋(张新锋) @冯彰显(冯彰显(黄芥子))\n\ndingtalk:cid-oona-grp:msg-score-1",
			LatestProgress:   "核查今早生产接口监控，重点确认 merge 和产品预览的低成功率是否涉及生产，并在群里反馈。",
			DingTalkAnchor:   "dingtalk:cid-oona-grp:msg-score-1",
			DingTalkConvType: "group",
			DingTalkSenderID: "uid-protea",
			SourceChannel:    "OONA 开发沟通群",
			SourceRequester:  "Protea",
			SourceProject:    "需求分析",
			UpdatedAt:        now.Add(-1 * time.Hour),
		}
		unrelatedMsgs := []struct {
			name   string
			sender string
			text   string
		}{
			{"prod monitor alert", "Protea", "@冯彰显(冯彰显(黄芥子)) @郭奕晗(郭奕晗) 今早生产接口监控有啥问题不"},
			{"tracking check", "Protea", "@冯彰显(冯彰显(黄芥子)) 确认下 OONA 埋点核对是否完成，群里回复下结果"},
			{"apigw scale", "杨伦凯", "@冯彰显(冯彰显(黄芥子)) 参与 P1 APIGW 扩容和滚动更新，修复 bffoona 流水线"},
			{"merge low rate", "Protea", "这个 merge 成功率有点离谱，产品预览的成功率也很低 @冯彰显(冯彰显(黄芥子))"},
		}
		for _, tc := range unrelatedMsgs {
			matched, score := FindMatchingActiveTaskForDingTalk([]domain.Task{oonaTask}, DingTalkEventMeta{
				CID:      "cid-oona-grp",
				ConvName: "OONA 开发沟通群",
				Sender:   tc.sender,
				Text:     tc.text,
			})
			if matched != nil || score >= 0.38 {
				t.Fatalf("case %q falsely matched %v (score=%.3f)", tc.name, matched, score)
			}
		}
	})
}

func TestParseHotkeySpec(t *testing.T) {
	const (
		modAlt     uint32 = 0x0001
		modControl uint32 = 0x0002
		modShift   uint32 = 0x0004
		modWin     uint32 = 0x0008
	)

	validCases := []struct {
		spec     string
		wantMods uint32
		wantVK   uint32
	}{
		{"Alt+Shift+N", modAlt | modShift, uint32('N')},
		{"Ctrl+Shift+Space", modControl | modShift, 0x20},
		{"control + win + f12", modControl | modWin, 0x7B},
		{"Alt+0", modAlt, uint32('0')},
		{"Shift+F1", modShift, 0x70},
	}

	for _, tc := range validCases {
		mods, vk, ok := desktop.ParseHotkeySpec(tc.spec)
		if !ok || mods != tc.wantMods || vk != tc.wantVK {
			t.Errorf("ParseHotkeySpec(%q) = (0x%x, 0x%x, %v), want (0x%x, 0x%x, true)",
				tc.spec, mods, vk, ok, tc.wantMods, tc.wantVK)
		}
	}

	invalidSpecs := []string{
		"",
		"   ",
		"N",
		"Alt+Shift",
		"Alt+A+B",
		"Ctrl+UnknownKey",
		"Alt+F13",
		"Alt++N",
	}
	for _, spec := range invalidSpecs {
		if mods, vk, ok := desktop.ParseHotkeySpec(spec); ok {
			t.Errorf("ParseHotkeySpec(%q) unexpectedly succeeded: mods=0x%x vk=0x%x", spec, mods, vk)
		}
	}
}

func TestDevOpsMultiRepoAndDeliverableExtraction(t *testing.T) {
	task := domain.Task{
		ID:            "tsk_demo_multi",
		Source:        domain.SourceYunxiao,
		ExternalID:    "a1b2c3d4e5f6",
		SourceProject: "SampleApp",
		Title:         "管理后台-上传素材失败",
		RepoPath:      "D:/multi-workspace",
		WorkspacePath: "D:/multi-workspace",
		Summary: strings.Join([]string{
			"已定位并修复 `app/sample-web` 批量导入问题（单号 PROJ-1461）。",
			"- 分支：`fix/proj-1461-batch-import` 已提交并通过 MR #126 (https://codeup.aliyun.com/org999/app/sample-web/change/126) 合入 `main`。",
			"- 流水线 `iot-web-sample-aliyun-ack-test` (ID 5376084, 运行 #123) 执行成功。",
			"- 技术隐患台账已登记为 BFF-20261204-01，SHA-256 核对一致。",
		}, "\n"),
	}

	if gotSerial := ExtractDevOpsSerial(task); gotSerial != "PROJ-1461" {
		t.Fatalf("ExtractDevOpsSerial = %q, want PROJ-1461", gotSerial)
	}
	if gotBranch := ExtractDevOpsBranchHint(task); gotBranch != "fix/proj-1461-batch-import" {
		t.Fatalf("ExtractDevOpsBranchHint = %q, want fix/proj-1461-batch-import", gotBranch)
	}

	hints := devopsRepoHints(task)
	if len(hints) == 0 || hints[0] != "sample-web" {
		t.Fatalf("expected sample-web as primary repo hint, got %v", hints)
	}

	refs := devopsExtractExplicitRefs(task)
	if refs.OrgID != "org999" || refs.RepoLeaf != "sample-web" || refs.RepoFullPath != "app/sample-web" {
		t.Fatalf("unexpected repo refs: %+v", refs)
	}
	if refs.MRID != "126" || !refs.MRMergedHint || !strings.HasSuffix(refs.MRURL, "/change/126") {
		t.Fatalf("unexpected MR refs: %+v", refs)
	}
	if refs.PipelineID != "5376084" || refs.PipelineName != "iot-web-sample-aliyun-ack-test" {
		t.Fatalf("unexpected pipeline refs: %+v", refs)
	}

	// Token-overlap pipeline match: repo hint "sample-web" matches "iot-web-sample-aliyun-ack-test"
	pipeListJSON := `{"pipelines":[
		{"id": 1001, "name": "billing-prod-deploy"},
		{"id": 5376084, "name": "iot-web-sample-aliyun-ack-test"}
	]}`
	pID, pName, _, pEnv := devopsMatchPipeline(pipeListJSON, "", "sample-web", hints)
	if pID != "5376084" || pName != "iot-web-sample-aliyun-ack-test" || pEnv != "test" {
		t.Fatalf("unexpected token-overlap pipeline match: id=%q name=%q env=%q", pID, pName, pEnv)
	}

	// MR detail fallback + explicit MRID match
	mrDetailJSON := `{"changeRequest":{"localId":126,"title":"fix(PROJ-1461): batch import","sourceBranch":"fix/proj-1461-batch-import","status":"MERGED","webUrl":"https://codeup.aliyun.com/org999/app/sample-web/change/126"}}`
	latestRunJSON := `{"pipelineId":5376084,"pipelineRunId":123,"pipelineName":"iot-web-sample-aliyun-ack-test","status":"SUCCESS"}`
	parsed := ParseYunxiaoDevOpsPayloads(YunxiaoDevOpsPayloads{
		OrgID:            "org999",
		RepoName:         "sample-web",
		TaskSerial:       "PROJ-1461",
		ExplicitMRID:     refs.MRID,
		ExplicitMRURL:    refs.MRURL,
		ExplicitMRMerged: refs.MRMergedHint,
		MRListRaw:        `{"result":[]}`,
		MRDetailRaw:      mrDetailJSON,
		LatestRunRaw:     latestRunJSON,
	})
	if parsed.MRID != "126" || parsed.MRStatus != "merged" || parsed.Branch != "fix/proj-1461-batch-import" {
		t.Fatalf("unexpected parsed MR/Branch: %+v", parsed)
	}
	if parsed.PipelineID != "5376084" || parsed.PipelineStatus != "success" || parsed.DeployEnv != "test" {
		t.Fatalf("unexpected parsed Pipeline: %+v", parsed)
	}
}

func TestDevOpsMatchPipelineNeverFuzzyPicksProdOverTestOrAlone(t *testing.T) {
	pipeListWithProdFirst := `{"pipelines":[
		{"id": 5407664, "name": "iot-pro-min-bffoona_release-prod", "url": "https://flow.aliyun.com/pipelines/5407664/current"},
		{"id": 5407665, "name": "iot-test-bffoona-daily", "url": "https://flow.aliyun.com/pipelines/5407665/current"}
	]}`
	pID, pName, _, pEnv := devopsMatchPipeline(pipeListWithProdFirst, "feat/wtfp-1987-onboarding", "bffoona", []string{"bffoona"})
	if pID != "5407665" || pName != "iot-test-bffoona-daily" || pEnv != "test" {
		t.Fatalf("expected non-prod test pipeline to win over prod, got id=%q name=%q env=%q", pID, pName, pEnv)
	}

	// If ONLY a prod pipeline exists and the task didn't explicitly mention prod, do NOT fuzzy-match it.
	onlyProd := `{"pipelines":[
		{"id": 5407664, "name": "iot-pro-min-bffoona_release-prod", "url": "https://flow.aliyun.com/pipelines/5407664/current"}
	]}`
	pID2, pName2, _, pEnv2 := devopsMatchPipeline(onlyProd, "feat/wtfp-1987-onboarding", "bffoona", []string{"bffoona"})
	if pID2 != "" || pName2 != "" || pEnv2 != "" {
		t.Fatalf("expected prod-only pipeline NOT to be fuzzy-matched for feature branch, got id=%q name=%q env=%q", pID2, pName2, pEnv2)
	}

	// Explicit prod pipeline name hint MUST still match.
	pID3, pName3, _, pEnv3 := devopsMatchPipeline(onlyProd, "release/prod", "bffoona", []string{"iot-pro-min-bffoona_release-prod"})
	if pID3 != "5407664" || pName3 != "iot-pro-min-bffoona_release-prod" || pEnv3 != "prod" {
		t.Fatalf("expected explicit prod hint to match, got id=%q name=%q env=%q", pID3, pName3, pEnv3)
	}
}
