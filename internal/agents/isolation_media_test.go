package agents

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"starhelm/internal/domain"
)

func TestResolveMediaReferencesAndUnifiedPromptAllSources(t *testing.T) {
	dtImg1 := `C:\StarHelm\tasks\dt_1\attachments\source_media\aaaa1111_err.png`
	dtImg2 := `C:\StarHelm\tasks\dt_1\attachments\source_media\bbbb2222_ui.jpg`
	dtFile := `C:\StarHelm\tasks\dt_1\attachments\source_media\cccc3333_design.html`
	yxImg := `C:\StarHelm\tasks\tsk_1\attachments\source_media\dddd4444_bug.png`
	yxExtra := `C:\StarHelm\tasks\tsk_1\attachments\source_media\eeee5555_extra.png`
	didaAtt := `C:\StarHelm\tasks\dida_1\attachments\source_media\ffff6666_spec.pdf`

	task := domain.Task{
		Title: "排查多来源图片与附件读取",
		Description: strings.Join([]string{
			"钉钉截图：[图片消息](mediaId=@lQLPJxx5cqHZQsnNAWzNBEiwYaGnpdIpSKYK3Yrt6qAgAA)",
			"另一张：[图片消息](mediaId=$iwEeAqNqcGcDAQTRCrAF0QbYBrAgZhZX2vX4IArdjIL5lRgAB9IB)",
			"设计稿：[文件] design.html fileId: fidABC1234567890",
			"下载失败图：[图片消息](mediaId=@lQLPMissing999999999999)",
			"云效截图：![图片](https://devops.aliyun.com/projex/api/workitem/file/url?fileIdentifier=9c6051b84693742bf6d166634d)",
			"云效未下载：![失败图](https://devops.aliyun.com/projex/api/workitem/file/url?fileIdentifier=deadbeef1234567890abcdef)",
			"滴答文档：[spec.pdf](https://api.dida365.com/api/v1/attachment/p1/t1/a1)",
			"普通链接：[Figma原型](https://www.figma.com/design/abc/test)",
		}, "\n"),
		LatestProgress: "最新截图 [图片消息](mediaId=@lQLPJxx5cqHZQsnNAWzNBEiwYaGnpdIpSKYK3Yrt6qAgAA)",
		SourceMedia: []domain.SourceMedia{
			{
				ID:        "dt_1",
				Name:      "err.png",
				Kind:      "image",
				Source:    "dingtalk",
				RemoteID:  "@lQLPJxx5cqHZQsnNAWzNBEiwYaGnpdIpSKYK3Yrt6qAgAA",
				RemoteURL: "dingtalk-media://@lQLPJxx5cqHZQsnNAWzNBEiwYaGnpdIpSKYK3Yrt6qAgAA",
				LocalPath: dtImg1,
			},
			{
				ID:        "dt_2",
				Name:      "ui.jpg",
				Kind:      "image",
				Source:    "dingtalk",
				RemoteID:  "$iwEeAqNqcGcDAQTRCrAF0QbYBrAgZhZX2vX4IArdjIL5lRgAB9IB",
				RemoteURL: "dingtalk-media://$iwEeAqNqcGcDAQTRCrAF0QbYBrAgZhZX2vX4IArdjIL5lRgAB9IB",
				LocalPath: dtImg2,
			},
			{
				ID:        "dt_3",
				Name:      "design.html",
				Kind:      "file",
				Source:    "dingtalk",
				RemoteID:  "fidABC1234567890",
				RemoteURL: "dingtalk-file://fileId:fidABC1234567890",
				LocalPath: dtFile,
			},
			{
				ID:        "yx_1",
				Name:      "bug.png",
				Kind:      "image",
				Source:    "yunxiao",
				RemoteID:  "9c6051b84693742bf6d166634d",
				RemoteURL: "https://devops.aliyun.com/projex/api/workitem/file/url?fileIdentifier=9c6051b84693742bf6d166634d",
				LocalPath: yxImg,
			},
			{
				// Non-inline Yunxiao workitem attachment (not mentioned in Description!)
				ID:        "yx_2",
				Name:      "extra.png",
				Kind:      "image",
				Source:    "yunxiao",
				RemoteID:  "6a52d621326360428007092a6f",
				LocalPath: yxExtra,
			},
			{
				ID:        "dida_1",
				Name:      "spec.pdf",
				Kind:      "file",
				Source:    "dida365",
				RemoteID:  "a1",
				RemoteURL: "https://api.dida365.com/api/v1/attachment/p1/t1/a1",
				LocalPath: didaAtt,
			},
			{
				// Public CDN image whose local download failed -> falls back to direct public URL
				ID:        "pub_1",
				Name:      "diagram.png",
				Kind:      "image",
				Source:    "local",
				RemoteURL: "https://cdn.example.com/diagram.png",
			},
		},
		Attachments: []domain.Attachment{
			{Name: "manual.log", StoredPath: `C:\StarHelm\tasks\dt_1\attachments\att_1_manual.log`},
		},
	}

	prompt := BuildUnifiedPrompt(task, nil, "", domain.IsolationHardDeny)

	// 1. Every materialized inline token is rewritten to its readable local file path!
	for _, want := range []string{
		"[图片消息](本地文件: " + dtImg1 + ")",
		"[图片消息](本地文件: " + dtImg2 + ")",
		"[文件] design.html (本地文件: " + dtFile + ")",
		"![图片](本地文件: " + yxImg + ")",
		"[spec.pdf](本地文件: " + didaAtt + ")",
		// Missing / unmaterialized auth-gated items get explicit honest annotation
		"@lQLPMissing999999999999，本地下载失败",
		"需登录鉴权且本地下载失败",
		// Normal external links stay completely untouched
		"[Figma原型](https://www.figma.com/design/abc/test)",
		// Non-inline Yunxiao attachment, public URL fallback, and user attachment all appear in the media section
		"关联文件与图片（可直接读取本机路径）：",
		yxExtra,
		"https://cdn.example.com/diagram.png（远程链接，本地缓存未就绪）",
		`C:\StarHelm\tasks\dt_1\attachments\att_1_manual.log`,
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected prompt to contain %q, got:\n%s", want, prompt)
		}
	}

	// 2. Resolved DingTalk mediaId must NOT remain bare without a local path
	if strings.Contains(prompt, "mediaId=@lQLPJxx5cqHZQsnNAWzNBEiwYaGnpdIpSKYK3Yrt6qAgAA") {
		t.Fatalf("expected resolved DingTalk mediaId to be rewritten to local path, got:\n%s", prompt)
	}
}

func TestBuildUnifiedPromptIncludesAllAssociatedContext(t *testing.T) {
	cmtImg := `C:\StarHelm\tasks\t1\attachments\source_media\cmt_shot.png`
	lcImg := `C:\StarHelm\tasks\t1\attachments\source_media\lc_shot.png`
	task := domain.Task{
		ID:              "t1",
		Source:          domain.SourceYunxiao,
		SourceLabel:     "云效 · WTFP-2300",
		SourceStatus:    "处理中",
		SourceChannel:   "APP & Darwin",
		SourceRequester: "产品小明",
		SourceAssignee:  "冯彰显",
		DueAt:           "2026-12-31 18:00",
		Tags:            []string{"发版规范", "P1"},
		Title:           "研发提测和发版规范",
		Description:     "整理团队双周迭代研发提测与发版规范文档。",
		Comments: []domain.TaskComment{
			{
				ID:          "c2",
				Author:      "我",
				Content:     "第二条评论：周三必须给出测试结论，补充截图 ![流程图](https://devops.aliyun.com/projex/api/workitem/file/url?fileIdentifier=111122223333444455556666)",
				CreatedAt:   "12-29 16:40",
				CreatedAtMs: 2000,
				Source:      "local",
				IsMine:      true,
				ReplyToAuthor: "产品小明",
			},
			{
				ID:          "c1",
				Author:      "产品小明",
				Content:     "第一条评论：功能测试和性能测试从周一开始同步进行。",
				CreatedAt:   "12-29 15:10",
				CreatedAtMs: 1000,
				Source:      "yunxiao",
			},
		},
		LinkedContexts: []domain.LinkedContext{
			{
				ID:           "lc_confirmed",
				Kind:         "dingtalk",
				State:        "confirmed",
				Channel:      "OONA 开发沟通群",
				Author:       "朱晨",
				OccurredAt:   "12-29 16:00",
				Detail:       "群里拍板：若核心功能周三未通过则顺延一天发版。[图片消息](mediaId=@lQLPLinked1234567890)",
				Media: []domain.SourceMedia{{
					ID:        "lc_m1",
					Name:      "lc_shot.png",
					Kind:      "image",
					Source:    "dingtalk",
					RemoteID:  "@lQLPLinked1234567890",
					LocalPath: lcImg,
				}},
			},
			{
				ID:      "lc_suggested",
				Kind:    "dingtalk",
				State:   "suggested",
				Summary: "未确认的噪声群消息不应注入",
			},
			{
				ID:      "lc_dismissed",
				Kind:    "yunxiao",
				State:   "dismissed",
				Summary: "已忽略的关联单不应注入",
			},
		},
		SourceEvents: []domain.SourceNoticeEvent{
			{ID: "ev1", Kind: "updated", Message: "云效状态流转为处理中"},
			{ID: "ev2", Kind: "updated", Message: "已忽略的通知不应出现", Dismissed: true},
		},
		SplitChildren: []domain.SplitChildRecord{
			{
				ID:            "sc1",
				Title:         "补齐发版卡点清单",
				RoleLabel:     "后端（自己）",
				OwnerScope:    "self",
				AssigneeName:  "冯彰显",
				YunxiaoSerial: "WTFP-2301",
				YunxiaoStatus: "处理中",
			},
		},
		ReviewFindings: []domain.ReviewFinding{
			{ID: "rf1", Severity: "high", File: "docs/release.md", Line: 42, Title: "缺少回滚门禁", Detail: "未写明发布失败时的回滚窗口"},
			{ID: "rf2", Severity: "low", Title: "已修复项不应出现", Resolved: true},
		},
		ReworkHistory: []domain.ReworkRecord{
			{ID: "rw1", Reason: "上一轮遗漏性能测试同步窗口说明"},
		},
		SourceMedia: []domain.SourceMedia{{
			ID:        "cmt_m1",
			Name:      "cmt_shot.png",
			Kind:      "image",
			Source:    "yunxiao",
			RemoteID:  "111122223333444455556666",
			LocalPath: cmtImg,
		}},
		ExtraNotes: "输出到正式文档库和笔记镜像。",
	}

	prompt := BuildUnifiedPrompt(task, nil, "", domain.IsolationHardDeny)

	for _, want := range []string{
		"来源：云效 · WTFP-2300",
		"所属项目/群聊：APP & Darwin",
		"提出人：产品小明",
		"截止时间：2026-12-31 18:00",
		"标签：发版规范、P1",
		"任务评论与备注：",
		"第一条评论：功能测试和性能测试从周一开始同步进行。",
		"第二条评论：周三必须给出测试结论",
		"回复 @产品小明",
		"![流程图](本地文件: " + cmtImg + ")",
		"已关联上下文：",
		"OONA 开发沟通群",
		"若核心功能周三未通过则顺延一天发版",
		"[图片消息](本地文件: " + lcImg + ")",
		"来源变更动态：",
		"云效状态流转为处理中",
		"已拆分子单与协作进展：",
		"WTFP-2301",
		"补齐发版卡点清单",
		"历史代码评审未解决问题：",
		"缺少回滚门禁",
		"历史返工记录：",
		"上一轮遗漏性能测试同步窗口说明",
		"输出到正式文档库和笔记镜像。",
		cmtImg,
		lcImg,
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("expected prompt to contain %q, got:\n%s", want, prompt)
		}
	}

	// Chronological order: c1 (CreatedAtMs=1000) must appear before c2 (CreatedAtMs=2000).
	idx1 := strings.Index(prompt, "第一条评论")
	idx2 := strings.Index(prompt, "第二条评论")
	if idx1 < 0 || idx2 < 0 || idx1 >= idx2 {
		t.Fatalf("expected comments sorted chronologically (c1 before c2), idx1=%d idx2=%d", idx1, idx2)
	}

	// Unconfirmed/dismissed/resolved items must NOT leak into prompt.
	for _, forbidden := range []string{
		"未确认的噪声群消息不应注入",
		"已忽略的关联单不应注入",
		"已忽略的通知不应出现",
		"已修复项不应出现",
	} {
		if strings.Contains(prompt, forbidden) {
			t.Fatalf("expected prompt NOT to contain %q, got:\n%s", forbidden, prompt)
		}
	}

	// Year-boundary & mixed-timestamp comment ordering must preserve Dec-29 before Jan-02.
	yearCmts := FormatTaskCommentsForPrompt([]domain.TaskComment{
		{ID: "jan", Author: "B", Content: "新年补充", CreatedAt: "2027-01-02 09:00"},
		{ID: "dec", Author: "A", Content: "年底结论", CreatedAt: "2026-12-29 18:00"},
	}, nil, 10, 4000)
	if len(yearCmts) != 2 || !strings.Contains(yearCmts[0], "年底结论") || !strings.Contains(yearCmts[1], "新年补充") {
		t.Fatalf("expected full-year comments sorted chronologically across year boundary, got %+v", yearCmts)
	}
}

func TestAttachDirRecursiveDetectionAndCodexAddDir(t *testing.T) {
	attachRoot := t.TempDir()
	// Empty dir -> dirExists true, dirHasFiles false
	if !dirExists(attachRoot) {
		t.Fatalf("expected dirExists true for temp dir")
	}
	if dirHasFiles(attachRoot) {
		t.Fatalf("expected dirHasFiles false for empty dir")
	}
	// Empty nested source_media dir -> still false
	nestedDir := filepath.Join(attachRoot, "source_media")
	if err := os.MkdirAll(nestedDir, 0o755); err != nil {
		t.Fatalf("mkdir nested: %v", err)
	}
	if dirHasFiles(attachRoot) {
		t.Fatalf("expected dirHasFiles false when only empty subdir exists")
	}
	// Place a staged file inside source_media -> dirHasFiles true!
	if err := os.WriteFile(filepath.Join(nestedDir, "img.png"), []byte("png"), 0o644); err != nil {
		t.Fatalf("write nested file: %v", err)
	}
	if !dirHasFiles(attachRoot) {
		t.Fatalf("expected dirHasFiles true when file exists in nested source_media/")
	}

	// Codex headless `codex exec` includes --add-dir when AttachDir has files,
	// while `codex exec resume` omits --add-dir (not supported by codex exec resume).
	execArgs := buildCodexArgs(RunSpec{AttachDir: attachRoot, PermissionMode: domain.PermAutonomousLocal}, "")
	if !slices.Contains(execArgs, "--add-dir") || !slices.Contains(execArgs, attachRoot) {
		t.Fatalf("expected codex exec args to include --add-dir %s, got %v", attachRoot, execArgs)
	}
	execResArgs := buildCodexArgs(RunSpec{AttachDir: attachRoot, PermissionMode: domain.PermAutonomousLocal}, "thread-1")
	if slices.Contains(execResArgs, "--add-dir") {
		t.Fatalf("expected codex exec resume args NOT to include unsupported --add-dir, got %v", execResArgs)
	}

	// Codex PTY (new & resume) BOTH include --add-dir when AttachDir exists!
	ptyNew, _, err := BuildPTYLaunchOptions(RunSpec{
		StationID:      domain.StationCodex,
		ExecutablePath: "codex.exe",
		AttachDir:      attachRoot,
	}, "", 120, 36)
	if err != nil || !slices.Contains(ptyNew.Args, "--add-dir") || !slices.Contains(ptyNew.Args, attachRoot) {
		t.Fatalf("expected codex PTY new args to include --add-dir %s, got %v (err=%v)", attachRoot, ptyNew.Args, err)
	}
	ptyRes, _, err := BuildPTYLaunchOptions(RunSpec{
		StationID:      domain.StationCodex,
		ExecutablePath: "codex.exe",
		AttachDir:      attachRoot,
	}, "codex-sid-1", 120, 36)
	if err != nil || !slices.Contains(ptyRes.Args, "--add-dir") || !slices.Contains(ptyRes.Args, attachRoot) {
		t.Fatalf("expected codex PTY resume args to include --add-dir %s, got %v (err=%v)", attachRoot, ptyRes.Args, err)
	}
}
