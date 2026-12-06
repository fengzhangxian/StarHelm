package scheduler

import (
	"context"
	"sync"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type schedTestRunner struct {
	id domain.StationID
}

func (r *schedTestRunner) StationID() domain.StationID { return r.id }
func (r *schedTestRunner) Start(ctx context.Context, spec agents.RunSpec, emit func(agents.AgentEvent)) (agents.SessionHandle, error) {
	return &schedTestSession{id: "sess_" + spec.RunID}, nil
}

type schedTestSession struct{ id string }

func (s *schedTestSession) SendInput(ctx context.Context, text string) error { return nil }
func (s *schedTestSession) Abort() error                                     { return nil }
func (s *schedTestSession) Detach() error                                    { return nil }
func (s *schedTestSession) SessionID() string                                { return s.id }
func (s *schedTestSession) Detachable() bool                                 { return false }

func TestParseFlexibleScheduleTime(t *testing.T) {
	if _, err := ParseFlexibleScheduleTime(""); err == nil {
		t.Fatal("expected error for empty input")
	}
	rfc, err := ParseFlexibleScheduleTime("2026-12-08T09:30:00+08:00")
	if err != nil {
		t.Fatalf("rfc3339 parse failed: %v", err)
	}
	if rfc.UTC().Format(time.RFC3339) != "2026-12-08T01:30:00Z" {
		t.Fatalf("unexpected UTC time: %s", rfc.UTC().Format(time.RFC3339))
	}
	loc, err := ParseFlexibleScheduleTime("2026-12-08 09:30")
	if err != nil {
		t.Fatalf("local parse failed: %v", err)
	}
	if loc.Location() != time.UTC {
		t.Fatalf("expected UTC location, got %v", loc.Location())
	}
}

func TestSnoozeShelveAndAutoWake(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var evMu sync.Mutex
	var wokenIDs []string
	sc := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, func(ev string, payload any) {
		if ev == "task:woken" {
			if m, ok := payload.(map[string]any); ok {
				evMu.Lock()
				wokenIDs = append(wokenIDs, m["taskId"].(string))
				evMu.Unlock()
			}
		}
	})

	created, err := sc.CreateTask(ctx, "local", "下午验证测试环境", "等发布完成再测", "", "", 3, false)
	if err != nil {
		t.Fatal(err)
	}

	past := time.Now().Add(-2 * time.Minute)
	if _, err := sc.ShelveTaskUntil(ctx, created.ID, &past); err == nil {
		t.Fatal("expected error when wakeAt is in the past")
	}

	wake1 := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	shelved, err := sc.ShelveTaskUntil(ctx, created.ID, &wake1)
	if err != nil {
		t.Fatalf("ShelveTaskUntil failed: %v", err)
	}
	if shelved.Status != domain.StatusShelved || shelved.ShelvedUntil == nil || !shelved.ShelvedUntil.Equal(wake1) {
		t.Fatalf("unexpected shelved state: status=%s wake=%v", shelved.Status, shelved.ShelvedUntil)
	}
	if !sc.hasPendingTaskSchedules.Load() {
		t.Fatal("expected hasPendingTaskSchedules=true after setting wake time")
	}

	// Update wake time in place on an already-shelved task
	wake2 := time.Now().Add(30 * time.Minute).UTC().Truncate(time.Second)
	updated, err := sc.ShelveTaskUntil(ctx, created.ID, &wake2)
	if err != nil {
		t.Fatalf("updating wake time failed: %v", err)
	}
	if updated.ShelvedUntil == nil || !updated.ShelvedUntil.Equal(wake2) {
		t.Fatalf("expected updated wake2=%v, got %v", wake2, updated.ShelvedUntil)
	}

	// Tick before wake2: stays shelved and keeps pending flag
	sc.tickTaskSchedules(ctx, wake2.Add(-5*time.Minute))
	cur, _ := st.GetTask(ctx, created.ID)
	if cur.Status != domain.StatusShelved {
		t.Fatalf("should still be shelved before wake time, got %s", cur.Status)
	}
	if !sc.hasPendingTaskSchedules.Load() {
		t.Fatal("expected hasPendingTaskSchedules=true while wake is still in future")
	}

	// Tick at wake2: wakes back to inbox, clears ShelvedUntil, emits task:woken, and clears pending flag
	sc.tickTaskSchedules(ctx, wake2.Add(1*time.Second))
	cur, _ = st.GetTask(ctx, created.ID)
	if cur.Status != domain.StatusInbox || cur.ShelvedUntil != nil {
		t.Fatalf("expected woken inbox task with nil ShelvedUntil, got status=%s wake=%v", cur.Status, cur.ShelvedUntil)
	}
	if sc.hasPendingTaskSchedules.Load() {
		t.Fatal("expected hasPendingTaskSchedules=false once no schedules remain (O(1) idle fast-path)")
	}
	evMu.Lock()
	gotWoken := len(wokenIDs) == 1 && wokenIDs[0] == created.ID
	evMu.Unlock()
	if !gotWoken {
		t.Fatalf("expected task:woken event for %s, got %v", created.ID, wokenIDs)
	}
}

func TestScheduleDispatchFireCancelAndColdBootGuard(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	reg := agents.NewRegistry()
	reg.Register(&schedTestRunner{id: domain.StationClaude})

	var evMu sync.Mutex
	var firedIDs []string
	sc := New(st, probe.New(), sources.NewSyncer(st), reg, nil, func(ev string, payload any) {
		if ev == "task:scheduled_fired" {
			if m, ok := payload.(map[string]any); ok {
				evMu.Lock()
				firedIDs = append(firedIDs, m["taskId"].(string))
				evMu.Unlock()
			}
		}
	})
	sc.mu.Lock()
	sc.stations = []domain.StationProbe{{ID: domain.StationClaude, Name: "Claude Code", Ready: true}}
	sc.mu.Unlock()

	created, err := sc.CreateTask(ctx, "local", "晚间重构任务", "整理日志模块", "", "", 3, false)
	if err != nil {
		t.Fatal(err)
	}

	runAt := time.Now().Add(1 * time.Hour).UTC().Truncate(time.Second)
	scheduled, err := sc.ScheduleDispatch(ctx, created.ID, runAt, domain.DispatchRequest{
		StationID:      domain.StationClaude,
		PermissionMode: domain.PermAutonomousLocal,
		ExtraNotes:     "跑完顺手检查单测",
	})
	if err != nil {
		t.Fatalf("ScheduleDispatch failed: %v", err)
	}
	if scheduled.Status != domain.StatusInbox || scheduled.ScheduledDispatchAt == nil || !scheduled.ScheduledDispatchAt.Equal(runAt) {
		t.Fatalf("unexpected scheduled task: status=%s at=%v", scheduled.Status, scheduled.ScheduledDispatchAt)
	}

	// Cancel clears schedule cleanly
	cancelled, err := sc.CancelScheduledDispatch(ctx, created.ID)
	if err != nil {
		t.Fatalf("CancelScheduledDispatch failed: %v", err)
	}
	if cancelled.ScheduledDispatchAt != nil || cancelled.ScheduledDispatch != nil {
		t.Fatal("expected cancelled schedule fields to be nil")
	}

	// Re-schedule and verify cold-boot guard (empty stations defers without failing)
	if _, err := sc.ScheduleDispatch(ctx, created.ID, runAt, domain.DispatchRequest{
		StationID:      domain.StationClaude,
		PermissionMode: domain.PermAutonomousLocal,
	}); err != nil {
		t.Fatal(err)
	}
	sc.mu.Lock()
	sc.stations = nil
	sc.mu.Unlock()

	sc.tickTaskSchedules(ctx, runAt.Add(10*time.Second))
	cur, _ := st.GetTask(ctx, created.ID)
	if cur.ScheduledDispatchAt == nil || cur.LastError != "" {
		t.Fatalf("expected cold-boot deferral with intact schedule and no error, got at=%v err=%q", cur.ScheduledDispatchAt, cur.LastError)
	}

	// Once stations are probed, next tick fires dispatch cleanly
	sc.mu.Lock()
	sc.stations = []domain.StationProbe{{ID: domain.StationClaude, Name: "Claude Code", Ready: true}}
	sc.mu.Unlock()

	sc.tickTaskSchedules(ctx, runAt.Add(15*time.Second))
	cur, _ = st.GetTask(ctx, created.ID)
	if cur.ScheduledDispatchAt != nil || cur.ScheduledDispatch != nil {
		t.Fatal("expected schedule fields cleared after firing")
	}
	if cur.Status != domain.StatusQueued && cur.Status != domain.StatusRunning {
		t.Fatalf("expected task dispatched to queued/running, got %s (err=%q)", cur.Status, cur.LastError)
	}
	evMu.Lock()
	gotFired := len(firedIDs) == 1 && firedIDs[0] == created.ID
	evMu.Unlock()
	if !gotFired {
		t.Fatalf("expected task:scheduled_fired event for %s, got %v", created.ID, firedIDs)
	}
}

func TestShelvingClearsPendingScheduledDispatch(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sc := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	sc.mu.Lock()
	sc.stations = []domain.StationProbe{{ID: domain.StationClaude, Name: "Claude Code", Ready: true}}
	sc.mu.Unlock()

	created, err := sc.CreateTask(ctx, "local", "先预约后搁置的任务", "", "", "", 1, false)
	if err != nil {
		t.Fatal(err)
	}
	runAt := time.Now().Add(45 * time.Minute).UTC()
	if _, err := sc.ScheduleDispatch(ctx, created.ID, runAt, domain.DispatchRequest{StationID: domain.StationClaude}); err != nil {
		t.Fatal(err)
	}
	shelved, err := sc.ShelveTask(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if shelved.Status != domain.StatusShelved || shelved.ScheduledDispatchAt != nil || shelved.ScheduledDispatch != nil {
		t.Fatalf("expected shelving to clear scheduled dispatch, got status=%s at=%v", shelved.Status, shelved.ScheduledDispatchAt)
	}
}

func TestEditTaskAsyncRemoteSyncCommitsLocallyAndBumpsVersion(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	sc := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), nil, nil)
	created, err := sc.CreateTask(ctx, "local", "设置截止时间性能测试", "原描述", "", "", 1, false)
	if err != nil {
		t.Fatal(err)
	}
	vBefore := sc.CurrentStateVersion()
	updated, err := sc.EditTask(ctx, domain.TaskEditRequest{
		TaskID:          created.ID,
		Title:           created.Title,
		Description:     created.Description,
		Due:             "2026-12-10 18:00",
		Priority:        5,
		AsyncRemoteSync: true,
	})
	if err != nil {
		t.Fatalf("EditTask(AsyncRemoteSync) failed: %v", err)
	}
	if updated.DueAt != "2026-12-10 18:00" || updated.Priority != 5 {
		t.Fatalf("unexpected updated task: due=%q prio=%d", updated.DueAt, updated.Priority)
	}
	if sc.CurrentStateVersion() <= vBefore {
		t.Fatalf("expected stateVersion > %d after EditTask, got %d", vBefore, sc.CurrentStateVersion())
	}
	persisted, err := st.GetTask(ctx, created.ID)
	if err != nil || persisted.DueAt != "2026-12-10 18:00" || persisted.Priority != 5 {
		t.Fatalf("expected durable SQLite persistence, got task=%+v err=%v", persisted, err)
	}
}
