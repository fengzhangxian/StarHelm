package scheduler

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestComputePostponedDue(t *testing.T) {
	ref := time.Date(2026, 12, 14, 0, 15, 0, 0, time.Local)
	cases := []struct {
		rawDue     string
		targetDate string
		want       string
	}{
		{"2026-12-13 23:59", "", "2026-12-14 23:59"},
		{"2026-12-13 18:30", "", "2026-12-14 18:30"},
		{"2026-12-13 00:00", "", "2026-12-14 23:59"},
		{"2026-12-13", "", "2026-12-14 23:59"},
		{"12-12 09:15", "2026-12-15", "2026-12-15 09:15"},
		{"", "", "2026-12-14 23:59"},
	}
	for _, tc := range cases {
		if got := ComputePostponedDue(tc.rawDue, tc.targetDate, ref); got != tc.want {
			t.Errorf("ComputePostponedDue(%q, %q) = %q, want %q", tc.rawDue, tc.targetDate, got, tc.want)
		}
	}
	// When postponing a same-day task whose clock time (18:00) has already passed at 20:17,
	// bump today's deadline to 23:59 instead of leaving it overdue at 18:00.
	lateRef := time.Date(2026, 12, 15, 20, 17, 0, 0, time.Local)
	if got := ComputePostponedDue("今日 18:00", "", lateRef); got != "2026-12-15 23:59" {
		t.Errorf("ComputePostponedDue(same-day past clock) = %q, want 2026-12-15 23:59", got)
	}
	if got := ComputePostponedDue("2026-12-15 18:00", "", lateRef); got != "2026-12-15 23:59" {
		t.Errorf("ComputePostponedDue(same-day iso past clock) = %q, want 2026-12-15 23:59", got)
	}
}

func TestPostponeTasksBatchAndUndoPreservesMetadata(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "starhelm.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)

	t1 := domain.Task{
		ID:          "task-dida-1",
		Source:      domain.SourceDida,
		Title:       "跟进算法库表优化",
		Description: "保留完整原始描述",
		Tags:        []string{"重要", "后端"},
		StartAt:     "2026-12-13 23:59",
		DueAt:       "2026-12-13 23:59",
		Status:      domain.StatusInbox,
		Priority:    3,
	}
	t2 := domain.Task{
		ID:          "task-local-2",
		Source:      domain.SourceLocal,
		Title:       "对比生产代码差异",
		Description: "保留本地描述",
		DueAt:       "2026-12-12 18:00",
		Status:      domain.StatusInbox,
		Priority:    5,
	}
	if err := st.SaveTask(ctx, t1); err != nil {
		t.Fatalf("SaveTask t1: %v", err)
	}
	if err := st.SaveTask(ctx, t2); err != nil {
		t.Fatalf("SaveTask t2: %v", err)
	}

	updated, prevDue, err := sched.PostponeTasks(ctx, []string{t1.ID, t2.ID, t1.ID}, "2026-12-14", nil)
	if err != nil {
		t.Fatalf("PostponeTasks: %v", err)
	}
	if len(updated) != 2 {
		t.Fatalf("expected 2 updated tasks, got %d", len(updated))
	}
	if prevDue[t1.ID] != "2026-12-13 23:59" || prevDue[t2.ID] != "2026-12-12 18:00" {
		t.Fatalf("unexpected prevDue: %#v", prevDue)
	}

	got1, _ := st.GetTask(ctx, t1.ID)
	if got1.DueAt != "2026-12-14 23:59" || got1.StartAt != "2026-12-14 23:59" {
		t.Fatalf("t1 due/start not aligned: due=%q start=%q", got1.DueAt, got1.StartAt)
	}
	if got1.Description != "保留完整原始描述" || len(got1.Tags) != 2 || got1.Priority != 3 {
		t.Fatalf("t1 metadata mutated unexpectedly: desc=%q tags=%v prio=%d", got1.Description, got1.Tags, got1.Priority)
	}

	got2, _ := st.GetTask(ctx, t2.ID)
	if got2.DueAt != "2026-12-14 18:00" || got2.Description != "保留本地描述" {
		t.Fatalf("t2 unexpected state: due=%q desc=%q", got2.DueAt, got2.Description)
	}

	// Undo via overrides must restore exact original due dates.
	restored, _, err := sched.PostponeTasks(ctx, []string{t1.ID, t2.ID}, "", prevDue)
	if err != nil {
		t.Fatalf("PostponeTasks undo: %v", err)
	}
	if len(restored) != 2 {
		t.Fatalf("expected 2 restored tasks, got %d", len(restored))
	}
	got1After, _ := st.GetTask(ctx, t1.ID)
	got2After, _ := st.GetTask(ctx, t2.ID)
	if got1After.DueAt != "2026-12-13 23:59" || got2After.DueAt != "2026-12-12 18:00" {
		t.Fatalf("undo did not restore exact due dates: t1=%q t2=%q", got1After.DueAt, got2After.DueAt)
	}
}
