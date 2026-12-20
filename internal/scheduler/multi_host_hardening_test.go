package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

type sharedLeaseEntry struct {
	owner     string
	expiresAt time.Time
}

type sharedLeaseBroker struct {
	mu          sync.Mutex
	leases      map[string]sharedLeaseEntry
	acquiredLog []string
	releasedLog []string
}

func newSharedLeaseBroker() *sharedLeaseBroker {
	return &sharedLeaseBroker{leases: map[string]sharedLeaseEntry{}}
}

type sharedBrokerSyncCoord struct {
	broker       *sharedLeaseBroker
	selfHostID   string
	selfHostName string
}

func (c *sharedBrokerSyncCoord) IsEnabled() bool      { return true }
func (c *sharedBrokerSyncCoord) SelfHostID() string   { return c.selfHostID }
func (c *sharedBrokerSyncCoord) SelfHostName() string { return c.selfHostName }
func (c *sharedBrokerSyncCoord) SpaceID() string      { return "space-hardening-test" }
func (c *sharedBrokerSyncCoord) Status(_ context.Context) *domain.SyncStatus {
	return &domain.SyncStatus{Enabled: true, SpaceID: "space-hardening-test", HostID: c.selfHostID, HostName: c.selfHostName}
}

func (c *sharedBrokerSyncCoord) AcquireLease(_ context.Context, logicalName, _ string, ttl time.Duration) (*domain.SyncLeaseToken, bool, error) {
	c.broker.mu.Lock()
	defer c.broker.mu.Unlock()
	now := time.Now()
	if cur, ok := c.broker.leases[logicalName]; ok && cur.owner != "" && cur.owner != c.selfHostID && cur.expiresAt.After(now) {
		return &domain.SyncLeaseToken{
			LogicalName: logicalName,
			OwnerHostID: cur.owner,
			ExpiresAtMs: cur.expiresAt.UnixMilli(),
		}, false, fmt.Errorf("lease held by %s", cur.owner)
	}
	exp := now.Add(ttl)
	c.broker.leases[logicalName] = sharedLeaseEntry{owner: c.selfHostID, expiresAt: exp}
	c.broker.acquiredLog = append(c.broker.acquiredLog, c.selfHostID+":"+logicalName)
	return &domain.SyncLeaseToken{
		LogicalName: logicalName,
		OwnerHostID: c.selfHostID,
		ExpiresAtMs: exp.UnixMilli(),
	}, true, nil
}

func (c *sharedBrokerSyncCoord) RenewLease(_ context.Context, tok *domain.SyncLeaseToken, ttl time.Duration) error {
	if tok == nil {
		return nil
	}
	c.broker.mu.Lock()
	defer c.broker.mu.Unlock()
	exp := time.Now().Add(ttl)
	c.broker.leases[tok.LogicalName] = sharedLeaseEntry{owner: c.selfHostID, expiresAt: exp}
	tok.ExpiresAtMs = exp.UnixMilli()
	return nil
}

func (c *sharedBrokerSyncCoord) ReleaseLease(_ context.Context, tok *domain.SyncLeaseToken) error {
	if tok == nil {
		return nil
	}
	c.broker.mu.Lock()
	defer c.broker.mu.Unlock()
	if cur, ok := c.broker.leases[tok.LogicalName]; ok && cur.owner == c.selfHostID {
		delete(c.broker.leases, tok.LogicalName)
	}
	c.broker.releasedLog = append(c.broker.releasedLog, c.selfHostID+":"+tok.LogicalName)
	return nil
}

func (c *sharedBrokerSyncCoord) IsLeaseHeldBySelf(logicalName string) bool {
	c.broker.mu.Lock()
	defer c.broker.mu.Unlock()
	cur, ok := c.broker.leases[logicalName]
	return ok && cur.owner == c.selfHostID && cur.expiresAt.After(time.Now())
}

func (c *sharedBrokerSyncCoord) IsLeaseHeldByOther(logicalName string) bool {
	c.broker.mu.Lock()
	defer c.broker.mu.Unlock()
	cur, ok := c.broker.leases[logicalName]
	return ok && cur.owner != "" && cur.owner != c.selfHostID && cur.expiresAt.After(time.Now())
}

func (c *sharedBrokerSyncCoord) PublishTaskRun(_ context.Context, _ domain.TaskRunProjection) error {
	return nil
}
func (c *sharedBrokerSyncCoord) UploadWorkspaceDelta(_ context.Context, _ string) (string, string, string, error) {
	return "", "", "", nil
}
func (c *sharedBrokerSyncCoord) HandoffTaskToLocal(_ context.Context, _ string) (string, string, error) {
	return "", "", nil
}
func (c *sharedBrokerSyncCoord) IngestHotOps(_ context.Context, _ []domain.SyncOp) (int, error) {
	return 0, nil
}
func (c *sharedBrokerSyncCoord) NotifyLocalWrite()                    {}
func (c *sharedBrokerSyncCoord) FlushPendingOps(_ context.Context) error { return nil }
func (c *sharedBrokerSyncCoord) OnSystemWake(_ context.Context)       {}

func TestMultiHostDueRemindersHoldWindowLeasePreventingPeerDuplicate(t *testing.T) {
	ctx := context.Background()
	broker := newSharedLeaseBroker()
	coordA := &sharedBrokerSyncCoord{broker: broker, selfHostID: "host-A", selfHostName: "PC-A"}
	coordB := &sharedBrokerSyncCoord{broker: broker, selfHostID: "host-B", selfHostName: "PC-B"}

	newPeer := func(coord domain.SyncCoordinator) (*Scheduler, *store.Store, *captureNotifier, *atomic.Int32) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		t.Cleanup(func() { _ = st.Close() })
		_, _ = st.UpdateSettings(ctx, func(c *domain.AppSettings) error {
			c.DNDEnabled = false
			c.SoundEnabled = true
			return nil
		})
		notif := &captureNotifier{}
		var emitted atomic.Int32
		sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), notif, func(ev string, _ any) {
			if ev == "task:due-reminder" {
				emitted.Add(1)
			}
		})
		sched.SetSyncCoordinator(coord)
		return sched, st, notif, &emitted
	}

	schedA, stA, notifA, emitA := newPeer(coordA)
	schedB, stB, notifB, emitB := newPeer(coordB)

	now := time.Date(2026, 12, 20, 14, 30, 10, 0, time.Local)
	schedA.startedAt = now.Add(-1 * time.Hour)
	schedB.startedAt = now.Add(-1 * time.Hour)

	dueTask := domain.Task{
		ID:      "tsk_due_mh_1",
		SyncKey: "local:tsk_due_mh_1",
		Source:  domain.SourceLocal,
		Title:   "多机防重复到期提醒测试",
		DueAt:   "2026-12-20 14:30",
		Status:  domain.StatusInbox,
	}
	if err := stA.SaveTask(ctx, dueTask); err != nil {
		t.Fatalf("stA SaveTask: %v", err)
	}
	if err := stB.SaveTask(ctx, dueTask); err != nil {
		t.Fatalf("stB SaveTask: %v", err)
	}

	expectedLease := fmt.Sprintf("worker:reminders:%d", now.Unix()/60)

	// Host A runs first -> acquires window-scoped lease and MUST NOT release it immediately.
	if gotA := schedA.CheckDueRemindersAt(ctx, now); gotA != 1 {
		t.Fatalf("expected Host A to fire 1 due reminder, got %d", gotA)
	}
	if emitA.Load() != 1 || len(notifA.notices) != 1 {
		t.Fatalf("expected Host A emit=1 notice=1, got emit=%d notice=%d", emitA.Load(), len(notifA.notices))
	}

	broker.mu.Lock()
	heldEntry, stillHeld := broker.leases[expectedLease]
	releasedCount := len(broker.releasedLog)
	broker.mu.Unlock()
	if !stillHeld || heldEntry.owner != "host-A" {
		t.Fatalf("expected window-scoped lease %q to remain held by host-A until TTL expiry, held=%v entry=%+v", expectedLease, stillHeld, heldEntry)
	}
	if releasedCount != 0 {
		t.Fatalf("expected CheckDueRemindersAt NOT to immediately release lease, got released=%v", broker.releasedLog)
	}

	// Host B checks within the same minute window before CRDT writeback propagates -> must be suppressed.
	if gotB := schedB.CheckDueRemindersAt(ctx, now.Add(5*time.Second)); gotB != 0 {
		t.Fatalf("expected Host B suppressed by window-scoped lease (0 reminders), got %d", gotB)
	}
	if emitB.Load() != 0 || len(notifB.notices) != 0 {
		t.Fatalf("expected Host B emit=0 notice=0, got emit=%d notice=%d", emitB.Load(), len(notifB.notices))
	}
}

func TestMultiHostWakeSnoozeUsesWakeScopedLeaseWithoutImmediateRelease(t *testing.T) {
	ctx := context.Background()
	broker := newSharedLeaseBroker()
	coordA := &sharedBrokerSyncCoord{broker: broker, selfHostID: "host-A", selfHostName: "PC-A"}
	coordB := &sharedBrokerSyncCoord{broker: broker, selfHostID: "host-B", selfHostName: "PC-B"}

	newPeer := func(coord domain.SyncCoordinator) (*Scheduler, *store.Store, *captureNotifier) {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		t.Cleanup(func() { _ = st.Close() })
		_, _ = st.UpdateSettings(ctx, func(c *domain.AppSettings) error {
			c.DNDEnabled = false
			return nil
		})
		notif := &captureNotifier{}
		sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), notif, nil)
		sched.SetSyncCoordinator(coord)
		return sched, st, notif
	}

	schedA, stA, notifA := newPeer(coordA)
	schedB, stB, notifB := newPeer(coordB)

	now := time.Now().UTC().Truncate(time.Second)
	wakeAt := now.Add(-1 * time.Minute)
	shelved := domain.Task{
		ID:           "tsk_wake_mh_1",
		ExternalID:   "REQ-901",
		SyncKey:      "yunxiao:org1:REQ-901",
		Source:       domain.SourceYunxiao,
		Title:        "多机防重复定时唤醒任务",
		Status:       domain.StatusShelved,
		ShelvedFrom:  domain.StatusInbox,
		ShelvedUntil: &wakeAt,
		CreatedAt:    now.Add(-time.Hour),
		UpdatedAt:    now.Add(-time.Hour),
	}
	if err := stA.SaveTask(ctx, shelved); err != nil {
		t.Fatalf("stA SaveTask: %v", err)
	}
	if err := stB.SaveTask(ctx, shelved); err != nil {
		t.Fatalf("stB SaveTask: %v", err)
	}

	expectedWakeLease := fmt.Sprintf("wake:%s:%d", shelved.SyncKey, wakeAt.Unix())

	// Host A runs tickTaskSchedules -> acquires wake-scoped lease, unshelves task, does NOT release lease.
	schedA.MarkPendingTaskSchedules()
	schedA.tickTaskSchedules(ctx, now)

	wokenA, _ := stA.GetTask(ctx, shelved.ID)
	if wokenA == nil || wokenA.Status != domain.StatusInbox {
		t.Fatalf("expected Host A to unshelve task to inbox, got %+v", wokenA)
	}
	if len(notifA.notices) != 1 {
		t.Fatalf("expected Host A to emit 1 wake notification, got %d", len(notifA.notices))
	}

	broker.mu.Lock()
	heldEntry, stillHeld := broker.leases[expectedWakeLease]
	releasedCount := len(broker.releasedLog)
	broker.mu.Unlock()
	if !stillHeld || heldEntry.owner != "host-A" {
		t.Fatalf("expected wake-scoped lease %q to remain held by host-A, held=%v entry=%+v", expectedWakeLease, stillHeld, heldEntry)
	}
	if releasedCount != 0 {
		t.Fatalf("expected tickTaskSchedules NOT to immediately release wake lease, got released=%v", broker.releasedLog)
	}

	// Host B runs tickTaskSchedules before CRDT sync propagates -> blocked by wake-scoped lease.
	schedB.MarkPendingTaskSchedules()
	schedB.tickTaskSchedules(ctx, now)

	stillShelvedB, _ := stB.GetTask(ctx, shelved.ID)
	if stillShelvedB == nil || stillShelvedB.Status != domain.StatusShelved {
		t.Fatalf("expected Host B task to remain shelved while wake lease held by Host A, got %+v", stillShelvedB)
	}
	if len(notifB.notices) != 0 {
		t.Fatalf("expected 0 duplicate wake notifications on Host B, got %d", len(notifB.notices))
	}
}

func TestDingTalkFallbackPollSkipsIdleCursorWritesAndDebouncesProcessedIDs(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	_, _ = st.UpdateSettings(ctx, func(c *domain.AppSettings) error {
		c.DingTalkAtMeAlways = true
		c.DingTalkWatchDirect = true
		c.DingTalkWatchGroup = false
		c.DingTalkActiveDays = []int{1, 2, 3, 4, 5, 6, 7}
		c.DingTalkStartTime = "00:00"
		c.DingTalkEndTime = "24:00"
		return nil
	})

	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, nil)
	w := sched.dtWorker
	w.fetchAtMeFn = func(_ context.Context, _ domain.AppSettings, _ int) ([]sources.DingTalkEventMeta, error) {
		return nil, nil
	}
	w.fetchRecentConvsFn = func(_ context.Context, _ domain.AppSettings, _ time.Time) ([]sources.DingTalkConversationSummary, error) {
		return nil, nil
	}

	// 1. Seed a recent cursor (2 minutes ago) -> idle fallback poll with 0 messages must NOT overwrite cursor KVs!
	initialCursor := time.Now().Add(-2 * time.Minute).Truncate(time.Second).Format(time.RFC3339)
	if err := st.SetKV(ctx, dtFallbackCursorKVKey, initialCursor); err != nil {
		t.Fatalf("SetKV cursor: %v", err)
	}
	if err := st.SetKV(ctx, dtFallbackCursorAtMeKVKey, initialCursor); err != nil {
		t.Fatalf("SetKV atme cursor: %v", err)
	}
	if err := st.SetKV(ctx, dtFallbackCursorConvKVKey, initialCursor); err != nil {
		t.Fatalf("SetKV conv cursor: %v", err)
	}

	created, err := w.RunFallbackPoll(ctx, false)
	if err != nil || created != 0 {
		t.Fatalf("expected idle RunFallbackPoll (0, nil), got (%d, %v)", created, err)
	}
	for _, k := range []string{dtFallbackCursorKVKey, dtFallbackCursorAtMeKVKey, dtFallbackCursorConvKVKey} {
		got, _ := st.GetKV(ctx, k)
		if got != initialCursor {
			t.Fatalf("expected idle poll NOT to rewrite %s: want %q, got %q", k, initialCursor, got)
		}
	}

	// 2. When lastCursorSyncAt is >=30m old, idle poll writes all 3 cursors once and then skips subsequent idle polls.
	w.lastCursorSyncAt = time.Now().Add(-31 * time.Minute)
	if _, err := w.RunFallbackPoll(ctx, false); err != nil {
		t.Fatalf("30m refresh RunFallbackPoll: %v", err)
	}
	refreshedAtMe, _ := st.GetKV(ctx, dtFallbackCursorAtMeKVKey)
	refreshedConv, _ := st.GetKV(ctx, dtFallbackCursorConvKVKey)
	refreshedRoot, _ := st.GetKV(ctx, dtFallbackCursorKVKey)
	if refreshedAtMe == initialCursor || refreshedAtMe != refreshedConv || refreshedAtMe != refreshedRoot {
		t.Fatalf("expected 30m idle poll to coalesce all 3 cursors to same new timestamp, got atme=%q conv=%q root=%q",
			refreshedAtMe, refreshedConv, refreshedRoot)
	}

	// Immediate follow-up idle poll must skip KV writes again.
	time.Sleep(1100 * time.Millisecond)
	if _, err := w.RunFallbackPoll(ctx, false); err != nil {
		t.Fatalf("follow-up idle RunFallbackPoll: %v", err)
	}
	afterFollowUp, _ := st.GetKV(ctx, dtFallbackCursorAtMeKVKey)
	if afterFollowUp != refreshedAtMe {
		t.Fatalf("expected follow-up idle poll to skip cursor KV write: want %q, got %q", refreshedAtMe, afterFollowUp)
	}

	// 3. Debounced persistProcessedMsgIDs buffers a burst of 20 messages in memory without writing KV on each message,
	// remains immediately visible to alreadyProcessedForKind, and flushes all 20 once on Stop().
	w.persistFlushDelay = 10 * time.Second
	for i := 0; i < 20; i++ {
		w.persistProcessedMsgIDs(ctx, "direct", fmt.Sprintf("burst-msg-%02d", i))
	}
	if rawBefore, _ := st.GetKV(ctx, dtProcessedMsgIDsKVKey); rawBefore != "" {
		t.Fatalf("expected debounced persistProcessedMsgIDs NOT to write KV immediately during burst, got %q", rawBefore)
	}
	if !w.alreadyProcessedForKind(ctx, "cid1", "burst-msg-19", "direct") {
		t.Fatalf("expected buffered msgID to be immediately visible via alreadyProcessedForKind")
	}
	w.Stop()
	rawAfter, _ := st.GetKV(ctx, dtProcessedMsgIDsKVKey)
	var stSaved dtPersistedProcessedState
	if err := json.Unmarshal([]byte(rawAfter), &stSaved); err != nil {
		t.Fatalf("expected Stop() to flush processed msgIDs JSON, got err=%v raw=%q", err, rawAfter)
	}
	if len(stSaved.Prios) != 20 {
		t.Fatalf("expected all 20 burst msgIDs persisted in single flush, got %d", len(stSaved.Prios))
	}
}

func TestDingTalkStandbySkipsYieldWhenRemoteHolderKnown(t *testing.T) {
	ctx := context.Background()
	broker := newSharedLeaseBroker()
	coordA := &sharedBrokerSyncCoord{broker: broker, selfHostID: "host-A", selfHostName: "PC-A"}
	coordB := &sharedBrokerSyncCoord{broker: broker, selfHostID: "host-B", selfHostName: "PC-B"}

	// Host A already holds worker:dingtalk_intake.
	if _, won, err := coordA.AcquireLease(ctx, "worker:dingtalk_intake", "dingtalk_worker", 2*time.Minute); !won || err != nil {
		t.Fatalf("Host A acquire failed: won=%v err=%v", won, err)
	}

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, nil)
	sched.SetSyncCoordinator(coordB)
	sched.dtWorker.intakeYieldDelay = 400 * time.Millisecond

	start := time.Now()
	if won := sched.dtWorker.acquireOrRenewIntakeLease(ctx); won {
		t.Fatalf("expected standby Host B NOT to win intake lease held by Host A")
	}
	elapsed := time.Since(start)
	if elapsed >= 200*time.Millisecond {
		t.Fatalf("expected standby Host B to skip yield timer when IsLeaseHeldByOther is true, took %v", elapsed)
	}
}

func TestSchedulerWidgetRefreshHintFiresOnlyOnStateMutations(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	sched := New(st, probe.New(), sources.NewSyncer(st), agents.NewRegistry(), &mockNotifier{}, nil)

	var reasons []string
	sched.SetWidgetRefreshHint(func(reason string) {
		reasons = append(reasons, reason)
	})

	sched.emit("task:screen", map[string]any{"taskId": "t1"})
	sched.emit("task:step", map[string]any{"taskId": "t1"})
	sched.emit("state:changed", nil)
	sched.emit("tasks:incoming", domain.IncomingTasksPayload{})

	if len(reasons) != 2 || reasons[0] != "state:changed" || reasons[1] != "tasks:incoming" {
		t.Fatalf("expected widget refresh hints only for [state:changed tasks:incoming], got %v", reasons)
	}
}
