package scheduler

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func TestWave24WebhookSSRFAndRedirectProtection(t *testing.T) {
	ctx := context.Background()
	rule := domain.AutomationRule{ID: "auto_w24", Name: "Wave24 Webhook Test"}
	run := domain.AutomationRun{ID: "arun_w24", AutomationID: rule.ID, Status: "completed"}

	// 1. Cloud metadata, link-local, unspecified, and multicast targets must be blocked.
	blockedURLs := []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://169.254.170.2/v2/credentials",
		"http://[::ffff:169.254.169.254]/latest/meta-data/",
		"http://[fe80::1]/hook",
		"http://0.0.0.0/hook",
		"http://[::]/hook",
		"http://224.0.0.1/hook",
		"http://[ff02::1]/hook",
	}
	for _, u := range blockedURLs {
		code, _, err := fireAutomationWebhook(ctx, domain.AutomationCallback{URL: u}, rule, run)
		if err == nil {
			t.Fatalf("expected SSRF target %q to be blocked, got status=%d err=nil", u, code)
		}
	}

	// 2. Invalid schemes and empty hosts must be rejected.
	invalidURLs := []string{
		"",
		"   ",
		"file:///etc/passwd",
		"ftp://example.com/hook",
		"gopher://127.0.0.1:6379/_INFO",
		"javascript:alert(1)",
		"http:///missing-host",
		"https://",
	}
	for _, u := range invalidURLs {
		if _, _, err := fireAutomationWebhook(ctx, domain.AutomationCallback{URL: u}, rule, run); err == nil {
			t.Fatalf("expected invalid webhook URL %q to fail", u)
		}
	}

	// 3. Verify dial-time guard blocks link-local/metadata/multicast/unspecified while allowing regular LAN/private IPs.
	for _, ipStr := range []string{"169.254.169.254", "fe80::1", "0.0.0.0", "::", "224.0.0.1", "ff02::1"} {
		ip := net.ParseIP(ipStr)
		if !isBlockedWebhookIP(ip) {
			t.Fatalf("expected IP %s to be blocked", ipStr)
		}
		if _, err := webhookSafeDialContext(ctx, "tcp", net.JoinHostPort(ipStr, "80")); err == nil {
			t.Fatalf("expected webhookSafeDialContext to reject %s", ipStr)
		}
	}
	for _, ipStr := range []string{"10.0.0.8", "172.16.1.20", "192.168.1.50", "127.0.0.1", "::1"} {
		ip := net.ParseIP(ipStr)
		if isBlockedWebhookIP(ip) {
			t.Fatalf("expected private/LAN/loopback webhook IP %s to be allowed", ipStr)
		}
	}

	// 4. Redirects must NEVER be followed and must NEVER leak X-StarHelm-Signature or custom headers.
	var targetHits atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+"/steal", http.StatusTemporaryRedirect)
	}))
	defer redirectSrv.Close()

	code, _, err := fireAutomationWebhook(ctx, domain.AutomationCallback{
		URL:    redirectSrv.URL,
		Secret: "top-secret-hmac-key",
		Headers: map[string]string{
			"Authorization": "Bearer super-secret-token",
			"X-Custom-Key":  "custom-val",
		},
	}, rule, run)
	if err == nil {
		t.Fatalf("expected 307 redirect webhook to fail rather than succeed")
	}
	if code != http.StatusTemporaryRedirect {
		t.Fatalf("expected HTTP 307 status code, got %d (err=%v)", code, err)
	}
	if hits := targetHits.Load(); hits != 0 {
		t.Fatalf("expected redirect target to receive 0 requests (no header/signature leak), got %d", hits)
	}

	// 5. Case-insensitive HTTP scheme to an allowed endpoint succeeds and sends signature + custom headers.
	var gotSig, gotAuth string
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotSig = r.Header.Get("X-StarHelm-Signature")
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("accepted"))
	}))
	defer okSrv.Close()

	upperURL := "HTTP://" + strings.TrimPrefix(okSrv.URL, "http://")
	code, snippet, err := fireAutomationWebhook(ctx, domain.AutomationCallback{
		URL:     upperURL,
		Secret:  "my-secret",
		Headers: map[string]string{"Authorization": "Bearer ok-token"},
	}, rule, run)
	if err != nil {
		t.Fatalf("expected valid webhook to succeed, got err=%v", err)
	}
	if code != http.StatusOK || snippet != "accepted" {
		t.Fatalf("unexpected webhook response: code=%d snippet=%q", code, snippet)
	}
	if !strings.HasPrefix(gotSig, "sha256=") || gotAuth != "Bearer ok-token" {
		t.Fatalf("expected signature and custom header on allowed endpoint, got sig=%q auth=%q", gotSig, gotAuth)
	}
}

func TestWave24NextCronTimeDSTFallBackNoDoubleFire(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("LoadLocation(America/New_York): %v", err)
	}

	// 2026-11-01 is US DST fall-back day: 01:59 EDT (-04:00) -> 01:00 EST (-05:00).
	// Step 1: starting before 01:30 EDT fires at 2026-11-01 01:30 EDT (05:30 UTC).
	before := time.Date(2026, 11, 1, 0, 30, 0, 0, loc)
	firstUTC, err := NextCronTime("30 1 * * *", before)
	if err != nil {
		t.Fatalf("NextCronTime before DST: %v", err)
	}
	firstLocal := firstUTC.In(loc)
	_, firstOff := firstLocal.Zone()
	if firstLocal.Year() != 2026 || firstLocal.Month() != 11 || firstLocal.Day() != 1 ||
		firstLocal.Hour() != 1 || firstLocal.Minute() != 30 || firstOff != -4*3600 {
		t.Fatalf("expected first fire at 2026-11-01 01:30 EDT (-04:00), got %v (off=%d)", firstLocal, firstOff)
	}

	// Step 2: advancing from 2026-11-01 01:30 EDT must NOT fire again at 2026-11-01 01:30 EST;
	// it must advance cleanly to 2026-11-02 01:30 EST (06:30 UTC).
	secondUTC, err := NextCronTime("30 1 * * *", firstLocal)
	if err != nil {
		t.Fatalf("NextCronTime after DST fire: %v", err)
	}
	secondLocal := secondUTC.In(loc)
	_, secondOff := secondLocal.Zone()
	if secondLocal.Year() != 2026 || secondLocal.Month() != 11 || secondLocal.Day() != 2 ||
		secondLocal.Hour() != 1 || secondLocal.Minute() != 30 || secondOff != -5*3600 {
		t.Fatalf("expected next fire at 2026-11-02 01:30 EST (-05:00), got %v (off=%d)", secondLocal, secondOff)
	}

	// Step 3: boundary case right at 01:59:30 EDT where the initial +1m crosses fall-back into 01:00 EST.
	edgeEDT := time.Date(2026, 11, 1, 1, 59, 30, 0, loc)
	for _, expr := range []string{"0 1 * * *", "30 1 * * *"} {
		nextUTC, nErr := NextCronTime(expr, edgeEDT)
		if nErr != nil {
			t.Fatalf("NextCronTime(%q, edgeEDT): %v", expr, nErr)
		}
		nextLocal := nextUTC.In(loc)
		if nextLocal.Day() != 2 {
			t.Fatalf("NextCronTime(%q, 01:59:30 EDT) double-fired on Nov 1: got %v", expr, nextLocal)
		}
	}
}

func TestWave24DefaultAutomationRetentionCeiling(t *testing.T) {
	sched, st := newWave3TestScheduler(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	// 1. Default ceiling (MaxRetainRuns == 0 && MaxRetainDays == 0) prunes >200 terminal runs & linked auto_tsk_* tasks.
	ruleCount := domain.AutomationRule{
		ID:            "auto_w24_default_count",
		Name:          "Default Count Ceiling",
		Prompt:        "check",
		Enabled:       true,
		Trigger:       domain.AutomationTrigger{Kind: "manual"},
		MaxRetainRuns: 0,
		MaxRetainDays: 0,
	}
	if err := st.SaveAutomation(ctx, ruleCount); err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}

	const totalTerminal = 215
	for i := 1; i <= totalTerminal; i++ {
		tid := fmt.Sprintf("auto_tsk_cnt_%03d", i)
		started := now.Add(-time.Duration(totalTerminal-i+1) * time.Minute)
		if err := st.SaveTask(ctx, domain.Task{
			ID:         tid,
			ExternalID: tid,
			Source:     domain.SourceLocal,
			Title:      fmt.Sprintf("Run %d", i),
			Status:     domain.StatusDone,
			CreatedAt:  started,
			UpdatedAt:  started,
		}); err != nil {
			t.Fatalf("SaveTask(%s): %v", tid, err)
		}
		if err := st.SaveAutomationRun(ctx, domain.AutomationRun{
			ID:           fmt.Sprintf("arun_cnt_%03d", i),
			AutomationID: ruleCount.ID,
			TaskID:       tid,
			Status:       "completed",
			StartedAt:    started,
		}); err != nil {
			t.Fatalf("SaveAutomationRun(%d): %v", i, err)
		}
	}
	// Add 1 active running run + task; running runs must never be pruned.
	if err := st.SaveTask(ctx, domain.Task{
		ID:         "auto_tsk_cnt_running",
		ExternalID: "auto_tsk_cnt_running",
		Source:     domain.SourceLocal,
		Title:      "Still Running",
		Status:     domain.StatusRunning,
		CreatedAt:  now,
		UpdatedAt:  now,
	}); err != nil {
		t.Fatalf("SaveTask running: %v", err)
	}
	if err := st.SaveAutomationRun(ctx, domain.AutomationRun{
		ID:           "arun_cnt_running",
		AutomationID: ruleCount.ID,
		TaskID:       "auto_tsk_cnt_running",
		Status:       "running",
		StartedAt:    now,
	}); err != nil {
		t.Fatalf("SaveAutomationRun running: %v", err)
	}

	deleted := sched.pruneAutomationRunsForRule(ctx, ruleCount)
	if deleted != totalTerminal-defaultMaxAutomationRetainRuns {
		t.Fatalf("expected %d excess terminal runs pruned under default ceiling, got %d", totalTerminal-defaultMaxAutomationRetainRuns, deleted)
	}
	// Oldest task should be removed; 16th (oldest kept of 200) and running task should remain.
	if tk, _ := st.GetTaskMeta(ctx, "auto_tsk_cnt_001"); tk != nil {
		t.Fatalf("expected pruned oldest linked task auto_tsk_cnt_001 to be deleted")
	}
	if tk, _ := st.GetTaskMeta(ctx, "auto_tsk_cnt_015"); tk != nil {
		t.Fatalf("expected pruned linked task auto_tsk_cnt_015 to be deleted")
	}
	if tk, _ := st.GetTaskMeta(ctx, "auto_tsk_cnt_016"); tk == nil {
		t.Fatalf("expected retained linked task auto_tsk_cnt_016 to exist")
	}
	if tk, _ := st.GetTaskMeta(ctx, "auto_tsk_cnt_running"); tk == nil {
		t.Fatalf("expected active running linked task to be preserved")
	}

	// 2. Default age ceiling (90 days) prunes terminal runs older than 90 days when both limits are 0.
	ruleAge := domain.AutomationRule{
		ID:            "auto_w24_default_age",
		Name:          "Default Age Ceiling",
		Prompt:        "check",
		Enabled:       true,
		Trigger:       domain.AutomationTrigger{Kind: "manual"},
		MaxRetainRuns: 0,
		MaxRetainDays: 0,
	}
	if err := st.SaveAutomation(ctx, ruleAge); err != nil {
		t.Fatalf("SaveAutomation age: %v", err)
	}
	for i := 1; i <= 3; i++ {
		_ = st.SaveAutomationRun(ctx, domain.AutomationRun{
			ID:           fmt.Sprintf("arun_old_%d", i),
			AutomationID: ruleAge.ID,
			Status:       "completed",
			StartedAt:    now.AddDate(0, 0, -(defaultMaxAutomationRetainDays + 5 + i)),
		})
	}
	for i := 1; i <= 4; i++ {
		_ = st.SaveAutomationRun(ctx, domain.AutomationRun{
			ID:           fmt.Sprintf("arun_fresh_%d", i),
			AutomationID: ruleAge.ID,
			Status:       "completed",
			StartedAt:    now.AddDate(0, 0, -i),
		})
	}
	if got := sched.pruneAutomationRunsForRule(ctx, ruleAge); got != 3 {
		t.Fatalf("expected 3 runs older than %d days pruned, got %d", defaultMaxAutomationRetainDays, got)
	}
	rem, err := st.ListAutomationRuns(ctx, ruleAge.ID, 50)
	if err != nil || len(rem) != 4 {
		t.Fatalf("expected 4 recent runs remaining, got %d (err=%v)", len(rem), err)
	}

	// 3. Explicit positive MaxRetainRuns is preserved verbatim (215 runs under MaxRetainRuns=250 must NOT be pruned).
	ruleExplicit := domain.AutomationRule{
		ID:            "auto_w24_explicit",
		Name:          "Explicit Retention",
		Prompt:        "check",
		Enabled:       true,
		Trigger:       domain.AutomationTrigger{Kind: "manual"},
		MaxRetainRuns: 250,
		MaxRetainDays: 0,
	}
	if err := st.SaveAutomation(ctx, ruleExplicit); err != nil {
		t.Fatalf("SaveAutomation explicit: %v", err)
	}
	for i := 1; i <= 215; i++ {
		_ = st.SaveAutomationRun(ctx, domain.AutomationRun{
			ID:           fmt.Sprintf("arun_exp_%03d", i),
			AutomationID: ruleExplicit.ID,
			Status:       "completed",
			StartedAt:    now.Add(-time.Duration(220-i) * time.Minute),
		})
	}
	if got := sched.pruneAutomationRunsForRule(ctx, ruleExplicit); got != 0 {
		t.Fatalf("expected explicit MaxRetainRuns=250 to preserve 215 runs verbatim, pruned=%d", got)
	}
}

func TestWave24TickAutomationsRespectsFreshRuleUnderMutex(t *testing.T) {
	sched, st := newWave3TestScheduler(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	pastDue := now.Add(-2 * time.Minute)

	// Rule A: due in initial snapshot, but concurrently disabled while tickAutomations waits on getAutoRuleMutex.
	ruleDisabled := domain.AutomationRule{
		ID:        "auto_w24_concurrent_disable",
		Name:      "Before Disable",
		Prompt:    "check",
		Enabled:   true,
		NextRunAt: &pastDue,
		Trigger:   domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 60},
	}
	if err := st.SaveAutomation(ctx, ruleDisabled); err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}

	// Rule B: already-executed slot in writeback ledger; concurrently edited title/prompt while tick waits on mutex.
	ruleSlot := domain.AutomationRule{
		ID:        "auto_w24_slot_edit",
		Name:      "Original Title",
		Prompt:    "original prompt",
		Enabled:   true,
		NextRunAt: &pastDue,
		Trigger:   domain.AutomationTrigger{Kind: "interval", IntervalMinutes: 30},
	}
	if err := st.SaveAutomation(ctx, ruleSlot); err != nil {
		t.Fatalf("SaveAutomation slot: %v", err)
	}
	slotKey := pastDue.UTC().Truncate(time.Minute).Format(time.RFC3339)
	slotWBKey := "auto_slot:" + storeSyncKeyForTest(ruleSlot) + ":" + slotKey
	if err := st.RecordWritebackSuccess(ctx, slotWBKey, ruleSlot.ID, domain.SourceLocal, ruleSlot.ID, slotKey); err != nil {
		t.Fatalf("RecordWritebackSuccess: %v", err)
	}

	// Hold both rule mutexes while starting tickAutomations, then mutate both rules in SQLite before releasing.
	muA := getAutoRuleMutex(ruleDisabled.ID)
	muB := getAutoRuleMutex(ruleSlot.ID)
	muA.Lock()
	muB.Lock()

	tickDone := make(chan struct{})
	go func() {
		defer close(tickDone)
		sched.tickAutomations(ctx, now)
	}()

	// Allow tickAutomations to finish ListAutomations and reach mutex acquisition.
	time.Sleep(40 * time.Millisecond)

	// Concurrently disable Rule A.
	disabledCopy := ruleDisabled
	disabledCopy.Enabled = false
	disabledCopy.NextRunAt = nil
	if err := st.SaveAutomation(ctx, disabledCopy); err != nil {
		t.Fatalf("SaveAutomation disable: %v", err)
	}

	// Concurrently edit Rule B's Name & Prompt while keeping it due.
	editedSlot := ruleSlot
	editedSlot.Name = "Updated Title From User"
	editedSlot.Prompt = "updated prompt from user"
	if err := st.SaveAutomation(ctx, editedSlot); err != nil {
		t.Fatalf("SaveAutomation edit slot: %v", err)
	}

	muA.Unlock()
	muB.Unlock()

	select {
	case <-tickDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for tickAutomations")
	}

	// Give any erroneously launched goroutine a brief moment so we would catch it.
	time.Sleep(50 * time.Millisecond)

	// Rule A must remain disabled and must NOT have created any run.
	gotA, err := st.GetAutomation(ctx, ruleDisabled.ID)
	if err != nil || gotA == nil {
		t.Fatalf("GetAutomation(A): %v", err)
	}
	if gotA.Enabled {
		t.Fatalf("expected concurrently disabled rule to stay disabled (stale snapshot must not overwrite)")
	}
	runsA, _ := st.ListAutomationRuns(ctx, ruleDisabled.ID, 5)
	if len(runsA) != 0 {
		t.Fatalf("expected 0 runs for concurrently disabled rule, got %d", len(runsA))
	}

	// Rule B must have advanced NextRunAt into the future AND preserved concurrent edits to Name & Prompt.
	gotB, err := st.GetAutomation(ctx, ruleSlot.ID)
	if err != nil || gotB == nil {
		t.Fatalf("GetAutomation(B): %v", err)
	}
	if gotB.Name != "Updated Title From User" || gotB.Prompt != "updated prompt from user" {
		t.Fatalf("concurrent edits to Rule B were clobbered: name=%q prompt=%q", gotB.Name, gotB.Prompt)
	}
	if gotB.NextRunAt == nil || !gotB.NextRunAt.After(now) {
		t.Fatalf("expected Rule B NextRunAt to advance after %v, got %v", now, gotB.NextRunAt)
	}
}

func storeSyncKeyForTest(rule domain.AutomationRule) string {
	return "auto:" + rule.ID
}
