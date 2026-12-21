package scheduler

import (
	"strings"
	"testing"

	"starhelm/internal/domain"
	"starhelm/internal/sources"
)

func TestWave46EnrichSplitProposalCoercesIncompatibleSubCategory(t *testing.T) {
	cfg := domain.DefaultSettings()

	taskParent := domain.Task{
		ID:              "t_yx_1794",
		Source:          domain.SourceYunxiao,
		ExternalID:      "wi_parent_1794",
		SourceProjectID: "proj_1",
		Title:           "WTFP-1794 父任务",
	}

	taskOnlySubCtx := sources.YunxiaoSplitContext{
		CanCreate:         true,
		OrgID:             "org_1",
		ProjectID:         "proj_1",
		DefaultTaskTypeID: "ba102e46bc6a8483d9b7f25c",
		DefaultReqTypeID:  "wt_req_default",
		DefaultBugTypeID:  "wt_bug_default",
		WorkitemTypes: []domain.YunxiaoWorkitemTypeOption{
			{ID: "ba102e46bc6a8483d9b7f25c", Name: "任务", Category: "Task", SubCompatible: true, SystemDefault: true},
			{ID: "wt_tech_opt", Name: "技术优化", Category: "Task", SubCompatible: true, SystemDefault: false},
			{ID: "wt_task_non_sub", Name: "非子项任务", Category: "Task", SubCompatible: false, SystemDefault: false},
			{ID: "wt_req_default", Name: "产品类需求", Category: "Req", SubCompatible: false, SystemDefault: true},
			{ID: "wt_bug_default", Name: "缺陷", Category: "Bug", SubCompatible: false, SystemDefault: true},
		},
	}

	prop := domain.SubtaskSplitProposal{
		Items: []domain.SubtaskSplitItem{
			{
				Role:             "backend",
				Title:            "后端：AI误判成Req的子项",
				WorkitemCategory: "Req",
				WorkitemTypeID:   "wt_req_default",
				WorkitemTypeName: "产品类需求",
			},
			{
				Role:             "frontend",
				Title:            "前端：非SubCompatible的Task类型",
				WorkitemCategory: "Task",
				WorkitemTypeID:   "wt_task_non_sub",
				WorkitemTypeName: "非子项任务",
			},
			{
				Role:             "app",
				Title:            "App：用户手动锁定的Req",
				WorkitemCategory: "Req",
				WorkitemTypeID:   "wt_req_default",
				WorkitemTypeName: "产品类需求",
				Locked:           true,
			},
		},
	}

	intelEnrichSplitProposal(&prop, taskParent, cfg, taskOnlySubCtx)

	// Item 0: AI Req -> coerced to Task + 任务
	if prop.Items[0].WorkitemCategory != "Task" || prop.Items[0].WorkitemTypeID != "ba102e46bc6a8483d9b7f25c" || prop.Items[0].WorkitemTypeName != "任务" {
		t.Fatalf("item 0 expected coerced to Task/任务, got cat=%q id=%q name=%q",
			prop.Items[0].WorkitemCategory, prop.Items[0].WorkitemTypeID, prop.Items[0].WorkitemTypeName)
	}
	// Item 1: non-SubCompatible Task -> replaced with SubCompatible default 任务
	if prop.Items[1].WorkitemCategory != "Task" || prop.Items[1].WorkitemTypeID != "ba102e46bc6a8483d9b7f25c" || prop.Items[1].WorkitemTypeName != "任务" {
		t.Fatalf("item 1 expected switched to SubCompatible Task/任务, got cat=%q id=%q name=%q",
			prop.Items[1].WorkitemCategory, prop.Items[1].WorkitemTypeID, prop.Items[1].WorkitemTypeName)
	}
	// Item 2: Locked Req -> preserved
	if prop.Items[2].WorkitemCategory != "Req" || prop.Items[2].WorkitemTypeID != "wt_req_default" {
		t.Fatalf("item 2 locked Req must be preserved, got cat=%q id=%q",
			prop.Items[2].WorkitemCategory, prop.Items[2].WorkitemTypeID)
	}

	// Under a Req parent where Req IS SubCompatible, Req must be preserved!
	reqAllowedSubCtx := sources.YunxiaoSplitContext{
		CanCreate:         true,
		OrgID:             "org_1",
		ProjectID:         "proj_1",
		DefaultTaskTypeID: "ba102e46bc6a8483d9b7f25c",
		DefaultReqTypeID:  "wt_req_default",
		WorkitemTypes: []domain.YunxiaoWorkitemTypeOption{
			{ID: "ba102e46bc6a8483d9b7f25c", Name: "任务", Category: "Task", SubCompatible: true, SystemDefault: true},
			{ID: "wt_req_default", Name: "产品类需求", Category: "Req", SubCompatible: true, SystemDefault: true},
		},
	}
	propReqParent := domain.SubtaskSplitProposal{
		Items: []domain.SubtaskSplitItem{
			{
				Role:             "backend",
				Title:            "后端子需求",
				WorkitemCategory: "Req",
			},
		},
	}
	intelEnrichSplitProposal(&propReqParent, taskParent, cfg, reqAllowedSubCtx)
	if propReqParent.Items[0].WorkitemCategory != "Req" || propReqParent.Items[0].WorkitemTypeID != "wt_req_default" {
		t.Fatalf("expected Req preserved when SubCompatible=true, got cat=%q id=%q",
			propReqParent.Items[0].WorkitemCategory, propReqParent.Items[0].WorkitemTypeID)
	}
}

func TestWave46SplitPromptEnforcesSubCompatibleTaskConstraint(t *testing.T) {
	cfg := domain.DefaultSettings()
	parent := domain.Task{
		ID:         "t_yx_1794",
		Source:     domain.SourceYunxiao,
		ExternalID: "wi_parent_1794",
		Title:      "WTFP-1794 任务拆解",
	}

	taskOnlyCtx := sources.YunxiaoSplitContext{
		WorkitemTypes: []domain.YunxiaoWorkitemTypeOption{
			{ID: "ba102e46bc6a8483d9b7f25c", Name: "任务", Category: "Task", SubCompatible: true, SystemDefault: true},
			{ID: "wt_req_default", Name: "产品类需求", Category: "Req", SubCompatible: false, SystemDefault: true},
		},
	}
	promptTaskOnly := intelBuildSplitPromptWithOptions(parent, "requirement", cfg, taskOnlyCtx, domain.SplitProposalOptions{}, nil, nil, "", nil, "", nil, false)
	if !strings.Contains(promptTaskOnly, `当前云效父单仅允许挂载 "Task"（任务）作为子项，所有条目的 workitemCategory 必须填 "Task"，严禁填 "Req" 或 "Bug"`) {
		t.Fatalf("expected strict Task-only SUB prompt constraint, got prompt:\n%s", promptTaskOnly)
	}

	multiCatCtx := sources.YunxiaoSplitContext{
		WorkitemTypes: []domain.YunxiaoWorkitemTypeOption{
			{ID: "ba102e46bc6a8483d9b7f25c", Name: "任务", Category: "Task", SubCompatible: true, SystemDefault: true},
			{ID: "wt_req_default", Name: "产品类需求", Category: "Req", SubCompatible: true, SystemDefault: true},
		},
	}
	promptMulti := intelBuildSplitPromptWithOptions(parent, "requirement", cfg, multiCatCtx, domain.SplitProposalOptions{}, nil, nil, "", nil, "", nil, false)
	if !strings.Contains(promptMulti, `"Task" / "Req"`) || strings.Contains(promptMulti, `严禁填 "Req" 或 "Bug"`) {
		t.Fatalf("expected multi-category SUB prompt listing Task / Req, got prompt:\n%s", promptMulti)
	}
}
