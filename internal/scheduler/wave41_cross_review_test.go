package scheduler

import (
	"context"
	"strings"
	"sync"
	"testing"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestWave41_RunCrossReviewPerTaskConcurrencyGuard(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	entered := make(chan struct{})
	proceed := make(chan struct{})
	var blockOnce sync.Once
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(ev string, _ any) {
		if ev == "state:changed" {
			blockOnce.Do(func() {
				close(entered)
				<-proceed
			})
		}
	})

	repoDir := t.TempDir()
	task := domain.Task{
		ID:            "tsk_w41_cr_concurrent",
		Source:        domain.SourceLocal,
		ExternalID:    "ext_w41_cr_concurrent",
		Title:         "并发交叉审查护栏验证",
		Status:        domain.StatusReview,
		WorkspacePath: repoDir,
		Summary:       "已完成代码修改与单元测试。",
		VerifyResult:  "go test ./... passed (exit 0)",
	}
	if err := st.SaveTask(ctx, task); err != nil {
		t.Fatalf("SaveTask: %v", err)
	}

	firstDone := make(chan error, 1)
	go func() {
		_, _, runErr := sched.RunCrossReview(ctx, task.ID, false)
		firstDone <- runErr
	}()

	// Wait until call #1 holds the active guard and has marked CrossReviewStatus = "running".
	<-entered

	// Concurrent overlapping call #2 on the same task must be rejected immediately without modifying state.
	findings2, engine2, err2 := sched.RunCrossReview(ctx, task.ID, false)
	if err2 == nil || !strings.Contains(err2.Error(), "正在交叉审查中") {
		t.Fatalf("expected overlapping RunCrossReview to fail with active guard error, got findings=%v engine=%q err=%v", findings2, engine2, err2)
	}

	mid, err := st.GetTask(ctx, task.ID)
	if err != nil || mid == nil {
		t.Fatalf("GetTask mid: %v", err)
	}
	if mid.CrossReviewStatus != "running" {
		t.Fatalf("overlapping call must not overwrite active running status, got %q", mid.CrossReviewStatus)
	}

	// Unblock call #1 and verify clean completion.
	close(proceed)
	if err1 := <-firstDone; err1 != nil {
		t.Fatalf("first RunCrossReview failed: %v", err1)
	}

	after, err := st.GetTask(ctx, task.ID)
	if err != nil || after == nil {
		t.Fatalf("GetTask after: %v", err)
	}
	if after.CrossReviewStatus != "passed" {
		t.Fatalf("expected CrossReviewStatus=passed after completion, got %q", after.CrossReviewStatus)
	}

	// Guard must have been released via defer so a subsequent call succeeds.
	if _, _, err3 := sched.RunCrossReview(ctx, task.ID, false); err3 != nil {
		t.Fatalf("subsequent RunCrossReview after completion should succeed, got: %v", err3)
	}
}

func TestWave41_RunCrossReviewRollbackNeverRestoresRunning(t *testing.T) {
	cases := []struct {
		name           string
		initialStatus  string
		initialFinding []domain.ReviewFinding
		wantStatus     string
	}{
		{
			name:           "preexisting_running_without_findings_clears_to_empty",
			initialStatus:  "running",
			initialFinding: nil,
			wantStatus:     "",
		},
		{
			name:          "preexisting_running_with_findings_falls_back_to_issues",
			initialStatus: "running",
			initialFinding: []domain.ReviewFinding{
				{Severity: "high", Title: "历史高危问题"},
			},
			wantStatus: "issues",
		},
		{
			name:           "preexisting_passed_restores_passed",
			initialStatus:  "passed",
			initialFinding: nil,
			wantStatus:     "passed",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatalf("store.Open: %v", err)
			}
			defer st.Close()

			runCtx, cancel := context.WithCancel(context.Background())
			var cancelOnce sync.Once
			sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(ev string, _ any) {
				if ev == "state:changed" {
					// Cancel immediately after RunCrossReview marks status="running" so rollback runs.
					cancelOnce.Do(cancel)
				}
			})

			task := domain.Task{
				ID:                "tsk_w41_rb_" + tc.name,
				Source:            domain.SourceLocal,
				ExternalID:        "ext_w41_rb_" + tc.name,
				Title:             "交叉审查回滚状态保护",
				Status:            domain.StatusReview,
				WorkspacePath:     t.TempDir(),
				CrossReviewStatus: tc.initialStatus,
				ReviewFindings:    tc.initialFinding,
			}
			if err := st.SaveTask(context.Background(), task); err != nil {
				t.Fatalf("SaveTask: %v", err)
			}

			_, _, runErr := sched.RunCrossReview(runCtx, task.ID, false)
			if runErr == nil {
				t.Fatalf("expected cancelled RunCrossReview to return error")
			}

			loaded, err := st.GetTask(context.Background(), task.ID)
			if err != nil || loaded == nil {
				t.Fatalf("GetTask: %v", err)
			}
			if loaded.CrossReviewStatus == "running" {
				t.Fatalf("CrossReviewStatus must NEVER remain stuck in running after rollback")
			}
			if loaded.CrossReviewStatus != tc.wantStatus {
				t.Fatalf("expected rollback CrossReviewStatus=%q, got %q", tc.wantStatus, loaded.CrossReviewStatus)
			}
		})
	}
}
