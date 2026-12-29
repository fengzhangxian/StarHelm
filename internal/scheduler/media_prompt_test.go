package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
)

func TestStageSourceMediaAndPreparePromptBatchSubtasks(t *testing.T) {
	ctx := context.Background()
	_, sched := newDestructiveHarness(t, 2, &destructiveRunner{id: domain.StationClaude})

	// Create two distinct real image files with the same basename "image.png" in different child source_media dirs
	sub1Dir := sched.workspace.SourceMediaDir("sub_dt_1")
	sub2Dir := sched.workspace.SourceMediaDir("sub_yx_2")
	if err := os.MkdirAll(sub1Dir, 0o755); err != nil {
		t.Fatalf("mkdir sub1Dir: %v", err)
	}
	if err := os.MkdirAll(sub2Dir, 0o755); err != nil {
		t.Fatalf("mkdir sub2Dir: %v", err)
	}
	img1Path := filepath.Join(sub1Dir, "image.png")
	img2Path := filepath.Join(sub2Dir, "image.png")
	if err := os.WriteFile(img1Path, []byte("fake-png-dingtalk-1"), 0o644); err != nil {
		t.Fatalf("write img1: %v", err)
	}
	if err := os.WriteFile(img2Path, []byte("fake-png-yunxiao-2222"), 0o644); err != nil {
		t.Fatalf("write img2: %v", err)
	}

	sub1 := domain.Task{
		ID:          "sub_dt_1",
		Source:      domain.SourceDingTalkDida,
		ExternalID:  "ext_dt_1",
		SourceLabel: "钉钉→滴答",
		Title:       "排查语音通话报错",
		Description: "现场截图：[图片消息](mediaId=@lQLPSub1Img1234567890)",
		Status:      domain.StatusArchived,
		SourceMedia: []domain.SourceMedia{{
			ID:        "dt_m_1",
			Name:      "image.png",
			Kind:      "image",
			Source:    "dingtalk",
			RemoteID:  "@lQLPSub1Img1234567890",
			RemoteURL: "dingtalk-media://@lQLPSub1Img1234567890",
			LocalPath: img1Path,
		}},
	}
	sub2 := domain.Task{
		ID:          "sub_yx_2",
		Source:      domain.SourceYunxiao,
		ExternalID:  "ext_yx_2",
		SourceLabel: "云效工作项",
		Title:       "修复归类异常",
		Description: "截图：![图片](https://devops.aliyun.com/projex/api/workitem/file/url?fileIdentifier=9c6051b84693742bf6d166634d)",
		Status:      domain.StatusArchived,
		SourceMedia: []domain.SourceMedia{{
			ID:        "yx_m_2",
			Name:      "image.png",
			Kind:      "image",
			Source:    "yunxiao",
			RemoteID:  "9c6051b84693742bf6d166634d",
			RemoteURL: "https://devops.aliyun.com/projex/api/workitem/file/url?fileIdentifier=9c6051b84693742bf6d166634d",
			LocalPath: img2Path,
		}},
	}
	// Legacy batch task whose own SourceMedia was empty (only inline tokens in Description)
	batch := domain.Task{
		ID:          "batch_media_1",
		Source:      domain.SourceLocal,
		ExternalID:  "batch_media_1",
		Title:       "批处理：排查语音通话报错 等 2 项",
		Description: formatBatchSubtaskSection(1, sub1) + "\n\n" + formatBatchSubtaskSection(2, sub2),
		Status:      domain.StatusQueued,
		Subtasks: []domain.BatchSubtask{
			{TaskID: sub1.ID, Title: sub1.Title, SourceLbl: sub1.SourceLabel},
			{TaskID: sub2.ID, Title: sub2.Title, SourceLbl: sub2.SourceLabel},
		},
		// Include one stale deleted path to verify it gets cleared rather than advertised!
		SourceMedia: []domain.SourceMedia{{
			ID:        "stale_1",
			Name:      "deleted.png",
			Kind:      "image",
			RemoteID:  "stale_rid",
			LocalPath: filepath.Join(t.TempDir(), "does-not-exist.png"),
		}},
	}
	for _, tk := range []domain.Task{sub1, sub2, batch} {
		if err := sched.store.SaveTask(ctx, tk); err != nil {
			t.Fatalf("save %s: %v", tk.ID, err)
		}
	}

	promptTask := batch
	sched.preparePromptTaskMedia(ctx, &promptTask, domain.DefaultSettings())

	// Both child images must be staged into batch's AttachDir/source_media/ with distinct non-colliding filenames!
	attachMediaDir := filepath.Join(sched.workspace.AttachDir(batch.ID), "source_media")
	stagedPaths := map[string]string{}
	for _, m := range promptTask.SourceMedia {
		if m.RemoteID == "stale_rid" && m.LocalPath != "" {
			t.Fatalf("expected stale deleted LocalPath to be cleared, got %q", m.LocalPath)
		}
		if m.RemoteID == "@lQLPSub1Img1234567890" || m.RemoteID == "9c6051b84693742bf6d166634d" {
			if m.LocalPath == "" || !strings.HasPrefix(strings.ToLower(filepath.Clean(m.LocalPath)), strings.ToLower(filepath.Clean(attachMediaDir))) {
				t.Fatalf("expected %s to be staged inside %s, got %q", m.RemoteID, attachMediaDir, m.LocalPath)
			}
			if _, err := os.Stat(m.LocalPath); err != nil {
				t.Fatalf("staged file missing on disk: %v", err)
			}
			stagedPaths[m.RemoteID] = m.LocalPath
		}
	}
	if len(stagedPaths) != 2 {
		t.Fatalf("expected 2 staged subtask images, got %+v", stagedPaths)
	}
	if stagedPaths["@lQLPSub1Img1234567890"] == stagedPaths["9c6051b84693742bf6d166634d"] {
		t.Fatalf("two distinct image.png files collided at %q", stagedPaths["@lQLPSub1Img1234567890"])
	}

	prompt := agents.BuildUnifiedPrompt(promptTask, promptTask.Subtasks, sched.workspace.AttachDir(batch.ID), domain.IsolationHardDeny)
	for rid, sp := range stagedPaths {
		if !strings.Contains(prompt, sp) {
			t.Fatalf("expected prompt to contain staged local path %q for %s, got:\n%s", sp, rid, prompt)
		}
	}
	if strings.Contains(prompt, "mediaId=@lQLPSub1Img1234567890") {
		t.Fatalf("expected bare DingTalk mediaId to be rewritten in batch prompt, got:\n%s", prompt)
	}
	if strings.Contains(prompt, "does-not-exist.png") {
		t.Fatalf("expected deleted stale path not to appear in prompt, got:\n%s", prompt)
	}
}

func TestFormatSourceUpdateSteerMessageResolvesDingTalkMedia(t *testing.T) {
	staged := `C:\StarHelm\tasks\dt_1\attachments\source_media\abcd1234_shot.png`
	msg := formatSourceUpdateSteerMessage(domain.Task{
		Title:           "排查弹窗问题",
		SourceUpdateMsg: "钉钉有新进展",
		LatestProgress:  "【进展】补充了截图 [图片消息](mediaId=@lQLPNewShot123456789)",
		SourceMedia: []domain.SourceMedia{{
			ID:        "dt_new",
			Name:      "shot.png",
			Kind:      "image",
			Source:    "dingtalk",
			RemoteID:  "@lQLPNewShot123456789",
			RemoteURL: "dingtalk-media://@lQLPNewShot123456789",
			LocalPath: staged,
		}},
	})
	if !strings.Contains(msg, "[图片消息](本地文件: "+staged+")") || !strings.Contains(msg, staged) {
		t.Fatalf("expected steer message to resolve DingTalk media to local path, got:\n%s", msg)
	}
	if strings.Contains(msg, "mediaId=@lQLPNewShot123456789") {
		t.Fatalf("expected raw mediaId to be replaced, got:\n%s", msg)
	}
}

func TestPrepareAndEnrichPromptIncludesParentDepBatchCommentsAndLinkedContexts(t *testing.T) {
	ctx := context.Background()
	_, sched := newDestructiveHarness(t, 2, &destructiveRunner{id: domain.StationClaude})

	// Seed a real file on the parent task's SourceMedia + confirmed LinkedContext media
	parentMediaDir := sched.workspace.SourceMediaDir("parent_req_1")
	if err := os.MkdirAll(parentMediaDir, 0o755); err != nil {
		t.Fatalf("mkdir parentMediaDir: %v", err)
	}
	parentImg := filepath.Join(parentMediaDir, "prd.png")
	if err := os.WriteFile(parentImg, []byte("fake-prd-png"), 0o644); err != nil {
		t.Fatalf("write parentImg: %v", err)
	}

	depTask := domain.Task{
		ID:           "dep_1",
		Source:       domain.SourceLocal,
		ExternalID:   "dep_1",
		SourceLabel:  "本地任务",
		Title:        "前置接口契约梳理",
		Status:       domain.StatusDone,
		Summary:      "已确认 v2 推荐接口返回新增 qualityScore 字段",
		VerifyResult: "单测通过",
		Comments: []domain.TaskComment{
			{ID: "dc1", Author: "我", Content: "前端字段名统一 camelCase", CreatedAt: "12-29 10:00", CreatedAtMs: 100},
		},
	}

	parentTask := domain.Task{
		ID:          "parent_req_1",
		Source:      domain.SourceYunxiao,
		ExternalID:  "yx_parent_1",
		SourceLabel: "云效 · WTFP-2400",
		Title:       "OONA 1.5 首页推荐升级",
		Description: "父需求说明：升级首页推荐排序链路并补全监控。",
		Status:      domain.StatusInbox,
		Comments: []domain.TaskComment{
			{ID: "pc1", Author: "产品", Content: "父需求评论：灰度开关默认关闭", CreatedAt: "12-29 11:00", CreatedAtMs: 200, Source: "yunxiao"},
		},
		LinkedContexts: []domain.LinkedContext{
			{
				ID:      "plc1",
				Kind:    "dingtalk",
				State:   "confirmed",
				Channel: "OONA 产品群",
				Author:  "运营同学",
				Detail:  "群讨论补充：新帖曝光权重先设 1.2x",
				Media: []domain.SourceMedia{{
					ID:        "pm1",
					Name:      "prd.png",
					Kind:      "image",
					Source:    "dingtalk",
					RemoteID:  "@lQLPParent12345",
					LocalPath: parentImg,
				}},
			},
		},
		SplitChildren: []domain.SplitChildRecord{
			{ID: "ch_self", Title: "服务端实现排序接口", RoleLabel: "后端（自己）", OwnerScope: "self", LocalTaskID: "child_1", YunxiaoSerial: "WTFP-2401", YunxiaoStatus: "待处理"},
			{ID: "ch_other", Title: "App 展示推荐标识", RoleLabel: "APP 开发", OwnerScope: "other", AssigneeName: "陈念鹏", YunxiaoSerial: "WTFP-2402", YunxiaoStatus: "处理中"},
		},
	}

	childTask := domain.Task{
		ID:              "child_1",
		Source:          domain.SourceYunxiao,
		ExternalID:      "yx_child_1",
		SourceLabel:     "云效 · WTFP-2401",
		Title:           "服务端实现排序接口",
		Description:     "实现首页推荐排序接口。",
		Status:          domain.StatusQueued,
		DependsOnTaskID: depTask.ID,
		Comments: []domain.TaskComment{
			{ID: "cc1", Author: "我", Content: "子任务本地评论：兼容老客户端空字段", CreatedAt: "12-29 14:00", CreatedAtMs: 300, Source: "local", IsMine: true},
		},
	}

	for _, tk := range []domain.Task{depTask, parentTask, childTask} {
		if err := sched.store.SaveTask(ctx, tk); err != nil {
			t.Fatalf("save %s: %v", tk.ID, err)
		}
	}

	promptTask := childTask
	sched.preparePromptTaskMedia(ctx, &promptTask, domain.DefaultSettings())
	sched.enrichPromptTaskRelations(ctx, &promptTask, domain.DefaultSettings())
	prompt := agents.BuildUnifiedPrompt(promptTask, promptTask.Subtasks, sched.workspace.AttachDir(childTask.ID), domain.IsolationHardDeny)

	for _, want := range []string{
		"子任务本地评论：兼容老客户端空字段",
		"【前置依赖任务上下文】",
		"已确认 v2 推荐接口返回新增 qualityScore 字段",
		"前端字段名统一 camelCase",
		"【所属父需求与同级拆单上下文】",
		"父需求评论：灰度开关默认关闭",
		"新帖曝光权重先设 1.2x",
		"WTFP-2402",
		"陈念鹏",
		"当前任务",
		"prd.png",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected enriched child prompt to contain %q, got:\n%s", want, prompt)
		}
	}

	// Verify formatBatchSubtaskSection carries subtask comments & confirmed linked contexts WITHOUT prematurely
	// turning unresolved media tokens into download-failure markers before preparePromptTaskMedia stages them!
	subWithCommentImg := domain.Task{
		ID:          "sub_cmt_img",
		Source:      domain.SourceDingTalkDida,
		ExternalID:  "ext_sub_cmt",
		SourceLabel: "钉钉→滴答",
		Title:       "子任务评论带图测试",
		Status:      domain.StatusArchived,
		Comments: []domain.TaskComment{
			{ID: "sc1", Author: "我", Content: "评论截图：[图片消息](mediaId=@lQLPSubCmtShot999)", CreatedAt: "12-29 15:00", CreatedAtMs: 500},
		},
	}
	rawSec := formatBatchSubtaskSection(1, subWithCommentImg)
	if !strings.Contains(rawSec, "mediaId=@lQLPSubCmtShot999") || strings.Contains(rawSec, "本地下载失败") {
		t.Fatalf("formatBatchSubtaskSection must preserve raw mediaId until final staging, got:\n%s", rawSec)
	}
	subCmtMediaDir := sched.workspace.SourceMediaDir(subWithCommentImg.ID)
	_ = os.MkdirAll(subCmtMediaDir, 0o755)
	subCmtImgPath := filepath.Join(subCmtMediaDir, "cmt.png")
	_ = os.WriteFile(subCmtImgPath, []byte("fake-cmt-png"), 0o644)
	subWithCommentImg.SourceMedia = []domain.SourceMedia{{
		ID: "sm_cmt", Name: "cmt.png", Kind: "image", Source: "dingtalk",
		RemoteID: "@lQLPSubCmtShot999", LocalPath: subCmtImgPath,
	}}
	_ = sched.store.SaveTask(ctx, subWithCommentImg)
	batchWithCmt := domain.Task{
		ID:          "batch_cmt_img",
		Source:      domain.SourceLocal,
		ExternalID:  "batch_cmt_img",
		Title:       "批处理评论带图",
		Description: rawSec,
		Status:      domain.StatusQueued,
		Subtasks:    []domain.BatchSubtask{{TaskID: subWithCommentImg.ID, Title: subWithCommentImg.Title}},
	}
	_ = sched.store.SaveTask(ctx, batchWithCmt)
	sched.preparePromptTaskMedia(ctx, &batchWithCmt, domain.DefaultSettings())
	batchPrompt := agents.BuildUnifiedPrompt(batchWithCmt, batchWithCmt.Subtasks, sched.workspace.AttachDir(batchWithCmt.ID), domain.IsolationHardDeny)
	if strings.Contains(batchPrompt, "mediaId=@lQLPSubCmtShot999") || strings.Contains(batchPrompt, "本地下载失败") || !strings.Contains(batchPrompt, "cmt.png") {
		t.Fatalf("expected batch comment mediaId to resolve cleanly to staged path, got:\n%s", batchPrompt)
	}

	// Verify formatBatchSubtaskSection carries parent comments & confirmed linked contexts too.
	sec := formatBatchSubtaskSection(1, parentTask)
	for _, want := range []string{"父需求评论：灰度开关默认关闭", "新帖曝光权重先设 1.2x", "WTFP-2401"} {
		if !strings.Contains(sec, want) {
			t.Fatalf("expected batch subtask section to contain %q, got:\n%s", want, sec)
		}
	}

	// Verify markLinkedContextsFedOnLaunch stamps FedToAgentAt and clears stale linked-context banner.
	sched.markLinkedContextsFedOnLaunch(ctx, parentTask.ID, map[string]bool{"plc1": true})
	afterParent, _ := sched.store.GetTask(ctx, parentTask.ID)
	if afterParent == nil || len(afterParent.LinkedContexts) == 0 || afterParent.LinkedContexts[0].FedToAgentAt == nil {
		t.Fatalf("expected FedToAgentAt to be stamped after launch, got %+v", afterParent)
	}
}
