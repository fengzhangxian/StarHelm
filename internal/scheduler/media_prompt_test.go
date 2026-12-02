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
