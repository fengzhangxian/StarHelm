package scheduler

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"starhelm/internal/domain"
)

func TestCrossReviewContext_ExcludesPreExistingDirtyAndIncludesCommits(t *testing.T) {
	ctx := context.Background()
	repoDir := t.TempDir()

	runGit := func(args ...string) string {
		t.Helper()
		out, err := intelRunGit(ctx, repoDir, 10*1e9, args...)
		if err != nil {
			t.Fatalf("git %v failed: %v", args, err)
		}
		return strings.TrimSpace(out)
	}

	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test User")

	bootPath := filepath.Join(repoDir, "BffoonaApplication.java")
	onboardPath := filepath.Join(repoDir, "OnboardingAgeController.java")
	if err := os.WriteFile(bootPath, []byte("class BffoonaApplication { void main() {} }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(onboardPath, []byte("class OnboardingAgeController { String age = \"under_13\"; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "initial")

	// Simulate an UNRELATED pre-existing dirty edit in the workspace BEFORE the task started
	if err := os.WriteFile(bootPath, []byte("class BffoonaApplication { /* unrelated local refactor */ }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	baseline, err := CaptureWorkspaceBaseline(ctx, repoDir)
	if err != nil {
		t.Fatalf("CaptureWorkspaceBaseline: %v", err)
	}

	// Now the agent commits the actual task change on OnboardingAgeController.java while BffoonaApplication.java stays untouched dirty
	if err := os.WriteFile(onboardPath, []byte("class OnboardingAgeController { String age = \"under_14\"; /* WTFP-1987 */ }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "OnboardingAgeController.java")
	runGit("commit", "-m", "feat(WTFP-1987): support under_14 and 14_17 age ranges")
	commitSHA := runGit("rev-parse", "--short", "HEAD")

	task := domain.Task{
		ID:            "tsk_cr_scope",
		Source:        domain.SourceYunxiao,
		ExternalID:    "WTFP-1987",
		Title:         "【服务端】Onboarding 问卷 v3：支持 Under 14 / 14-17 新枚举",
		WorkspacePath: repoDir,
		Summary:       "已完成新枚举支持并提交 " + commitSHA + "，本地单元测试与接口验收通过。",
		Baseline:      baseline,
		Files: []domain.FileChange{
			{Path: "BffoonaApplication.java"},
			{Path: "OnboardingAgeController.java"},
		},
	}

	bundle := intelCollectCrossReviewGitBundle(ctx, task, intelMaxCrossDiffSize)

	if len(bundle.ExcludedPreExisting) != 1 || bundle.ExcludedPreExisting[0] != "BffoonaApplication.java" {
		t.Fatalf("expected BffoonaApplication.java to be excluded as pre-existing dirty, got %+v", bundle.ExcludedPreExisting)
	}
	if strings.Contains(bundle.DiffText, "BffoonaApplication.java") {
		t.Fatalf("unrelated pre-existing dirty file leaked into diff:\n%s", bundle.DiffText)
	}
	if !strings.Contains(bundle.DiffText, "OnboardingAgeController.java") || !strings.Contains(bundle.DiffText, "under_14") {
		t.Fatalf("expected committed OnboardingAgeController.java diff even when working tree has unrelated dirty file, got:\n%s", bundle.DiffText)
	}
	if !strings.Contains(bundle.CommitLog, "WTFP-1987") {
		t.Fatalf("expected commit log to include task commit, got %q", bundle.CommitLog)
	}
}

func TestCrossReviewContext_FairPerFileBudgetingAndFullPrompt(t *testing.T) {
	ctx := context.Background()
	repoDir := t.TempDir()

	runGit := func(args ...string) {
		t.Helper()
		if _, err := intelRunGit(ctx, repoDir, 10*1e9, args...); err != nil {
			t.Fatalf("git %v failed: %v", args, err)
		}
	}

	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test User")

	bigFile := filepath.Join(repoDir, "A_LargeGenerated.java")
	smallFile := filepath.Join(repoDir, "Z_CriticalService.java")
	if err := os.WriteFile(bigFile, []byte("class A {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(smallFile, []byte("class Z {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")

	// Make A_LargeGenerated.java produce ~28KB of diff and Z_CriticalService.java a small critical diff
	var bigBuf strings.Builder
	bigBuf.WriteString("class A {\n")
	for i := 0; i < 600; i++ {
		bigBuf.WriteString("    public static final String FIELD_" + strings.Repeat("X", 30) + " = \"val\";\n")
	}
	bigBuf.WriteString("}\n")
	if err := os.WriteFile(bigFile, []byte(bigBuf.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(smallFile, []byte("class Z { boolean checkUnder14() { return true; } }\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	task := domain.Task{
		ID:            "tsk_cr_budget",
		Source:        domain.SourceYunxiao,
		ExternalID:    "WTFP-2000",
		Title:         "问卷兼容改造",
		Description:   strings.Repeat("详细需求说明", 200) + "，关键验收点：兼容 under_13 读取。",
		ExtraNotes:    "必须兼容旧版游客合并接口。",
		Fields:        []domain.TaskField{{Key: "所属模块", Value: "Onboarding"}},
		Comments:      []domain.TaskComment{{Author: "产品", Content: "skip 时不传年龄枚举"}},
		Summary:       "已完成改动并通过单元测试与 MySQL 8.4 验证。",
		VerifyResult:  "",
		WorkspacePath: repoDir,
		DevOps: &domain.DevOpsStatus{
			RepoName:       "bffoona",
			Branch:         "feat/wtfp-2000",
			MRStatus:       "opened",
			PipelineStatus: "success",
			DeployEnv:      "test",
		},
		Files: []domain.FileChange{
			{Path: "A_LargeGenerated.java"},
			{Path: "Z_CriticalService.java"},
		},
	}

	// Even with a tight 24KB total cap, fair per-file budgeting must include Z_CriticalService.java!
	bundle := intelCollectCrossReviewGitBundle(ctx, task, 24*1024)
	if !strings.Contains(bundle.DiffText, "Z_CriticalService.java") || !strings.Contains(bundle.DiffText, "checkUnder14") {
		t.Fatalf("expected small critical file to be preserved under per-file budgeting, got diff len=%d", len(bundle.DiffText))
	}
	if len(bundle.TruncatedFiles) != 1 || bundle.TruncatedFiles[0] != "A_LargeGenerated.java" {
		t.Fatalf("expected only A_LargeGenerated.java to be truncated, got %+v", bundle.TruncatedFiles)
	}

	rc := intelCrossReviewContext{
		Task:                 task,
		WorkspacePath:        repoDir,
		ScopedFiles:          bundle.ScopedFiles,
		DiffStat:             bundle.DiffStat,
		DiffText:             bundle.DiffText,
		TruncatedFiles:       bundle.TruncatedFiles,
		ScreenTail:           "mvn test -> Tests run: 18, Failures: 0, BUILD SUCCESS",
		StepHighlights:       []string{"[15:01 CMD] mvn test -Dtest=OnboardingTest"},
		ReadOnlyToolsEnabled: true,
	}

	prompt := intelBuildCrossReviewPromptFull(rc)
	for _, want := range []string{
		"兼容 under_13 读取",
		"必须兼容旧版游客合并接口",
		"所属模块：Onboarding",
		"skip 时不传年龄枚举",
		"BUILD SUCCESS",
		"mvn test -Dtest=OnboardingTest",
		"流水线=success",
		"只读文件查看工具",
	} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("cross-review prompt missing %q", want)
		}
	}

	// Static fallback must recognize verification evidence in summary/screen/devops and NOT false-positive
	staticFindings := intelStaticCrossReviewFull(rc)
	for _, f := range staticFindings {
		if strings.Contains(f.Title, "验证") {
			t.Fatalf("unexpected missing-verification false positive when evidence exists: %+v", f)
		}
	}
}
