package scheduler

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func initTestGitRepoWithEdit(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "main.go")
	run("commit", "-m", "init")
	// Pre-existing uncommitted edit performed in the external session BEFORE calling adopt_session!
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() { println(\"fixed\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAdoptExternalSessionCreatesTaskIncludesExistingEditsAndWatchesTranscript(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	repoDir := initTestGitRepoWithEdit(t)
	// Create a synthetic Claude-style JSONL transcript
	transcriptDir := filepath.Join(t.TempDir(), ".claude", "projects", "demo")
	if err := os.MkdirAll(transcriptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	transcriptFile := filepath.Join(transcriptDir, "conv-adopt-001.jsonl")
	initialJSONL := `{"type":"user","message":{"role":"user","content":"帮我修复 main.go 输出"}}` + "\n" +
		`{"type":"assistant","message":{"role":"assistant","stop_reason":"tool_use","content":[{"type":"text","text":"正在定位 main.go"}]}}` + "\n"
	if err := os.WriteFile(transcriptFile, []byte(initialJSONL), 0o644); err != nil {
		t.Fatal(err)
	}

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	defer func() {
		// clean up background watcher cleanly
		tasks, _ := st.ListTasksLight(ctx)
		for _, tk := range tasks {
			sched.stopAdoptedWatcher(tk.ID)
		}
	}()

	res, err := sched.AdoptExternalSession(ctx, domain.AdoptExternalSessionRequest{
		Title:          "外部会话修复 main.go",
		Description:    "排查并修复 main.go 输出",
		RepoPath:       repoDir,
		Engine:         "claude",
		SessionID:      "conv-adopt-001",
		TranscriptPath: transcriptFile,
	})
	if err != nil {
		t.Fatalf("AdoptExternalSession: %v", err)
	}
	if !res.Created || res.Task == nil {
		t.Fatalf("expected new task created, got %+v", res)
	}
	if res.AttachMode != "transcript" {
		t.Fatalf("expected attachMode=transcript, got %q", res.AttachMode)
	}
	if res.Task.Status != domain.StatusRunning || res.Task.StationID != domain.StationClaude {
		t.Fatalf("expected running claude task, got status=%s station=%s", res.Task.Status, res.Task.StationID)
	}
	// Requirement #3: existing uncommitted edits MUST be included (Baseline.PreExistingDirty must be empty!).
	if res.Task.Baseline != nil && len(res.Task.Baseline.PreExistingDirty) != 0 {
		t.Fatalf("expected Baseline.PreExistingDirty cleared so existing edits are included, got %+v", res.Task.Baseline.PreExistingDirty)
	}
	if res.FileCount < 1 {
		t.Fatalf("expected main.go working-tree edit captured in FileCount, got %d", res.FileCount)
	}

	// Idempotent re-adoption with same SessionID must NOT create a duplicate task!
	res2, err := sched.AdoptExternalSession(ctx, domain.AdoptExternalSessionRequest{
		Title:          "重复调用",
		RepoPath:       repoDir,
		Engine:         "claude",
		SessionID:      "conv-adopt-001",
		TranscriptPath: transcriptFile,
		Summary:        "已完成 main.go 修改",
	})
	if err != nil {
		t.Fatalf("AdoptExternalSession idempotent: %v", err)
	}
	if res2.Created || !res2.AlreadyAdopted || res2.Task.ID != res.Task.ID {
		t.Fatalf("expected idempotent update on %s, got created=%v already=%v id=%s", res.Task.ID, res2.Created, res2.AlreadyAdopted, res2.Task.ID)
	}

	// Simulate external transcript growing with final assistant reply -> watcher updates live screen!
	finalJSONL := initialJSONL + `{"type":"assistant","message":{"role":"assistant","stop_reason":"end_turn","content":[{"type":"text","text":"已修复 main.go 并验证通过。"}]}}` + "\n"
	if err := os.WriteFile(transcriptFile, []byte(finalJSONL), 0o644); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(4 * time.Second)
	var syncedScreen string
	var lastScr string
	for time.Now().Before(deadline) {
		scr, _ := st.GetTaskScreen(ctx, res.Task.ID)
		lastScr = scr
		if strings.Contains(scr, "已修复 main.go 并验证通过") {
			syncedScreen = scr
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if !strings.Contains(syncedScreen, "已修复 main.go 并验证通过") {
		t.Fatalf("expected transcript watcher to sync final reply to task screen, got %q", lastScr)
	}
}

func TestAdoptExternalSessionAttachesToExistingTaskByExternalIDAndGenericClient(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	existing := domain.Task{
		ID:         "tsk_yx_1987",
		Source:     domain.SourceYunxiao,
		ExternalID: "WTFP-1987",
		Title:      "【服务端】Onboarding 问卷 v3",
		Status:     domain.StatusInbox,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := st.SaveTask(ctx, existing); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	res, err := sched.AdoptExternalSession(ctx, domain.AdoptExternalSessionRequest{
		TaskID:    "WTFP-1987",
		Engine:    "cursor",
		SessionID: "cursor-chat-xyz",
		Summary:   "正在 Cursor 中排查接口兼容问题",
	})
	if err != nil {
		t.Fatalf("AdoptExternalSession existing: %v", err)
	}
	if res.Created || res.Task.ID != "tsk_yx_1987" {
		t.Fatalf("expected attach to existing tsk_yx_1987, got created=%v id=%s", res.Created, res.Task.ID)
	}
	if res.AttachMode != "external" || res.Task.StationID != domain.StationCursor || res.Task.Status != domain.StatusRunning {
		t.Fatalf("unexpected external attach result: mode=%s station=%s status=%s", res.AttachMode, res.Task.StationID, res.Task.Status)
	}
}

func TestAdoptExternalSessionGuardsNonGitCwdNonJsonlAndSendSteer(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	// Empty non-git temp dir simulates desktop client CWD (e.g. C:\Users\Admin or System32)
	nonGitCwd := t.TempDir()
	// Non-JSONL file must NOT be accepted as a transcript!
	bogusFile := filepath.Join(nonGitCwd, "notes.txt")
	if err := os.WriteFile(bogusFile, []byte("not a transcript"), 0o644); err != nil {
		t.Fatal(err)
	}

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	res, err := sched.AdoptExternalSession(ctx, domain.AdoptExternalSessionRequest{
		Title:          "纯讨论外部会话",
		CallerCwd:      nonGitCwd,
		TranscriptPath: bogusFile,
	})
	if err != nil {
		t.Fatalf("AdoptExternalSession: %v", err)
	}
	if res.Task.IsCodeTask || res.Task.WorkspacePath != "" {
		t.Fatalf("expected non-git callerCwd NOT treated as code workspace, got isCode=%v ws=%q", res.Task.IsCodeTask, res.Task.WorkspacePath)
	}
	if res.AttachMode != "external" || res.TranscriptPath != "" {
		t.Fatalf("expected non-jsonl transcriptPath rejected, got mode=%s tp=%q", res.AttachMode, res.TranscriptPath)
	}
	// SendSteer on generic external session must fail cleanly with clear message instead of crashing/queuing.
	if sErr := sched.SendSteer(ctx, res.Task.ID, "继续"); sErr == nil || !strings.Contains(sErr.Error(), "原客户端") {
		t.Fatalf("expected clear SendSteer error on external station, got %v", sErr)
	}
}

func TestAdoptExternalSessionIncludeExistingFalseClearsFilesAndSynthesizesResumeCmd(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	repoDir := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		if _, stderr, gErr := runGitHidden(ctx, repoDir, "", args...); gErr != nil {
			t.Fatalf("git %v: %v (%s)", args, gErr, string(stderr))
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(repoDir, "a.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")
	if err := os.WriteFile(filepath.Join(repoDir, "a.txt"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(string, any) {})
	incTrue := true
	res1, err := sched.AdoptExternalSession(ctx, domain.AdoptExternalSessionRequest{
		Title:                  "文档任务",
		RepoPath:               repoDir,
		Engine:                 "cursor",
		SessionID:              "ext-sess-clean",
		IncludeExistingChanges: &incTrue,
	})
	if err != nil {
		t.Fatalf("first adopt: %v", err)
	}
	if res1.FileCount != 1 || len(res1.Task.Files) != 1 {
		t.Fatalf("expected 1 dirty file included on first adopt, got fileCount=%d files=%d", res1.FileCount, len(res1.Task.Files))
	}

	// Re-adopt with includeExistingChanges=false -> must snapshot PreExistingDirty and clear stale Files to 0!
	incFalse := false
	res2, err := sched.AdoptExternalSession(ctx, domain.AdoptExternalSessionRequest{
		TaskID:                 res1.Task.ID,
		RepoPath:               repoDir,
		Engine:                 "cursor",
		SessionID:              "ext-sess-clean",
		IncludeExistingChanges: &incFalse,
	})
	if err != nil {
		t.Fatalf("second adopt: %v", err)
	}
	if res2.FileCount != 0 || len(res2.Task.Files) != 0 {
		t.Fatalf("expected includeExistingChanges=false to clear stale files, got fileCount=%d files=%d", res2.FileCount, len(res2.Task.Files))
	}
	if res2.Task.Baseline == nil || len(res2.Task.Baseline.PreExistingDirty) == 0 {
		t.Fatalf("expected Baseline.PreExistingDirty populated when includeExistingChanges=false")
	}

	// Verify resume command synthesis from transcript paths
	if got := synthesizeOrcaResumeCmdFromTranscriptPath(`C:\Users\Admin\.gemini\antigravity-cli\brain\bd20a2eb-cdb6-4d77-90a4-92789b78a607\.system_generated\logs\transcript.jsonl`); got != "agy --conversation bd20a2eb-cdb6-4d77-90a4-92789b78a607" {
		t.Fatalf("unexpected agy resume cmd: %q", got)
	}
	if got := synthesizeOrcaResumeCmdFromTranscriptPath(`/home/u/.claude/projects/foo/11111111-2222-3333-4444-555555555555.jsonl`); got != "claude --resume 11111111-2222-3333-4444-555555555555" {
		t.Fatalf("unexpected claude resume cmd: %q", got)
	}
}
