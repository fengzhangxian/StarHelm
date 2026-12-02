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
