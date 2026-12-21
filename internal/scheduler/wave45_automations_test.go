package scheduler

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestWave45RunAutomationNowPreservesFutureNextRunAt(t *testing.T) {
	sched, st := newWave3TestScheduler(t)
	ctx := context.Background()

	futureNext := time.Now().UTC().Add(15 * time.Minute).Truncate(time.Second)
	rule := domain.AutomationRule{
		ID:        "auto_w45_next_run",
		Name:      "Wave45 Future NextRunAt Guard",
		Prompt:    "check status",
		StationID: "nonexistent-station",
		Enabled:   true,
		Trigger: domain.AutomationTrigger{
			Kind:     "cron",
			CronExpr: "* * * * *",
		},
		NextRunAt: &futureNext,
	}
	if err := st.SaveAutomation(ctx, rule); err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}

	// RunAutomationNow is triggered by tickAutomations after NextRunAt has already been advanced
	// to a future timestamp; it must preserve that future NextRunAt instead of double-advancing.
	_, _ = sched.RunAutomationNow(ctx, rule.ID, "cron", "")

	reloaded, err := st.GetAutomation(ctx, rule.ID)
	if err != nil || reloaded == nil {
		t.Fatalf("GetAutomation: %v", err)
	}
	if reloaded.NextRunAt == nil || !reloaded.NextRunAt.Equal(futureNext) {
		t.Fatalf("expected future NextRunAt %v to be preserved, got %v", futureNext, reloaded.NextRunAt)
	}

	// When NextRunAt is already in the past (not yet advanced), RunAutomationNow must advance it into the future.
	pastNext := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Second)
	reloaded.NextRunAt = &pastNext
	if err := st.SaveAutomation(ctx, *reloaded); err != nil {
		t.Fatalf("SaveAutomation pastNext: %v", err)
	}

	beforeAdvance := time.Now().UTC()
	_, _ = sched.RunAutomationNow(ctx, rule.ID, "cron", "")

	advanced, err := st.GetAutomation(ctx, rule.ID)
	if err != nil || advanced == nil {
		t.Fatalf("GetAutomation after past advance: %v", err)
	}
	if advanced.NextRunAt == nil || !advanced.NextRunAt.After(beforeAdvance) {
		t.Fatalf("expected past NextRunAt to be recomputed into the future (> %v), got %v", beforeAdvance, advanced.NextRunAt)
	}
}

func TestWave45RunAutomationNowDispatchErrorPreservesOverlappingRunningStatus(t *testing.T) {
	sched, st := newWave3TestScheduler(t)
	ctx := context.Background()
	now := time.Now().UTC()

	rule := domain.AutomationRule{
		ID:            "auto_w45_overlap",
		Name:          "Wave45 Overlapping Run Status",
		Prompt:        "check overlap",
		StationID:     "nonexistent-station",
		Enabled:       true,
		SkipIfRunning: false,
		LastStatus:    "running",
		Trigger:       domain.AutomationTrigger{Kind: "manual"},
	}
	if err := st.SaveAutomation(ctx, rule); err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}

	// Seed active Run #1 with a running task.
	activeTask := domain.Task{
		ID:         "auto_tsk_w45_active",
		ExternalID: "auto_tsk_w45_active",
		Source:     domain.SourceLocal,
		Title:      "[自动] Run 1",
		Status:     domain.StatusRunning,
		CreatedAt:  now.Add(-2 * time.Minute),
		UpdatedAt:  now.Add(-1 * time.Minute),
	}
	if err := st.SaveTask(ctx, activeTask); err != nil {
		t.Fatalf("SaveTask active: %v", err)
	}
	activeRun := domain.AutomationRun{
		ID:             "arun_w45_active",
		AutomationID:   rule.ID,
		AutomationName: rule.Name,
		TriggerReason:  "manual",
		TaskID:         activeTask.ID,
		Status:         "running",
		StartedAt:      now.Add(-2 * time.Minute),
	}
	if err := st.SaveAutomationRun(ctx, activeRun); err != nil {
		t.Fatalf("SaveAutomationRun active: %v", err)
	}

	// Run #2 fails dispatch (unknown station), but Run #1 is still actively running.
	failedRun, dispErr := sched.RunAutomationNow(ctx, rule.ID, "manual", "")
	if dispErr == nil {
		t.Fatalf("expected Dispatch error for nonexistent station")
	}
	if failedRun.Status != "failed" {
		t.Fatalf("expected Run #2 status=failed, got %q", failedRun.Status)
	}

	reloaded, err := st.GetAutomation(ctx, rule.ID)
	if err != nil || reloaded == nil {
		t.Fatalf("GetAutomation: %v", err)
	}
	if reloaded.LastStatus != "running" {
		t.Fatalf("expected rule.LastStatus to remain 'running' while Run #1 is still active, got %q", reloaded.LastStatus)
	}

	// Once Run #1 is no longer active, a subsequent dispatch failure must transition LastStatus to "failed".
	activeTask.Status = domain.StatusDone
	if err := st.SaveTask(ctx, activeTask); err != nil {
		t.Fatalf("SaveTask done: %v", err)
	}
	fin := time.Now().UTC()
	activeRun.Status = "completed"
	activeRun.FinishedAt = &fin
	if err := st.SaveAutomationRun(ctx, activeRun); err != nil {
		t.Fatalf("SaveAutomationRun completed: %v", err)
	}

	if _, dispErr2 := sched.RunAutomationNow(ctx, rule.ID, "manual", ""); dispErr2 == nil {
		t.Fatalf("expected second Dispatch error for nonexistent station")
	}
	reloaded2, err := st.GetAutomation(ctx, rule.ID)
	if err != nil || reloaded2 == nil {
		t.Fatalf("GetAutomation after Run #1 completed: %v", err)
	}
	if reloaded2.LastStatus != "failed" {
		t.Fatalf("expected rule.LastStatus='failed' when no overlapping run is active, got %q", reloaded2.LastStatus)
	}
}

func TestWave45BlockedWebhookAddrPrefixes(t *testing.T) {
	blocked := []string{
		"0.0.0.1",
		"::ffff:0.0.0.1",
		"192.0.0.1",
		"198.18.0.1",
		"198.19.255.254",
		"240.0.0.1",
		"255.255.255.255",
		"64:ff9b::7f00:1",
		"64:ff9b::169.254.169.254",
		"64:ff9b:1::1",
		"64:ff9b::7f00:1%eth0",
	}
	for _, s := range blocked {
		addr := netip.MustParseAddr(s)
		if !isBlockedWebhookAddr(addr) {
			t.Fatalf("expected isBlockedWebhookAddr(%q) == true", s)
		}
	}

	allowed := []string{
		"1.1.1.1",
		"8.8.8.8",
		"192.168.1.50",
		"10.0.0.8",
		"127.0.0.1",
		"::1",
		"2606:4700:4700::1111",
	}
	for _, s := range allowed {
		addr := netip.MustParseAddr(s)
		if isBlockedWebhookAddr(addr) {
			t.Fatalf("expected isBlockedWebhookAddr(%q) == false", s)
		}
	}

	for _, u := range []string{
		"http://0.0.0.1/hook",
		"http://[::ffff:0.0.0.1]/hook",
		"http://[64:ff9b::7f00:1]/hook",
		"http://198.18.0.1/hook",
		"http://240.0.0.1/hook",
	} {
		if _, err := validateWebhookURL(u); err == nil {
			t.Fatalf("expected validateWebhookURL(%q) to reject blocked target", u)
		}
	}
	if _, err := validateWebhookURL("https://1.1.1.1/hook"); err != nil {
		t.Fatalf("expected validateWebhookURL(https://1.1.1.1/hook) to succeed, got %v", err)
	}
}
