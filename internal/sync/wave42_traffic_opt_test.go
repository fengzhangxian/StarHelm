package sync

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

type wave42CountingMailbox struct {
	*mailbox.MemoryMailbox
	getCount atomic.Int32
	putCount atomic.Int32
}

var _ mailbox.ExtendedMailbox = (*wave42CountingMailbox)(nil)

func newWave42CountingMailbox() *wave42CountingMailbox {
	return &wave42CountingMailbox{
		MemoryMailbox: mailbox.NewMemoryMailbox(true),
	}
}

func (m *wave42CountingMailbox) Get(ctx context.Context, key string) ([]byte, string, error) {
	m.getCount.Add(1)
	return m.MemoryMailbox.Get(ctx, key)
}

func (m *wave42CountingMailbox) Put(ctx context.Context, key string, data []byte) (string, error) {
	m.putCount.Add(1)
	return m.MemoryMailbox.Put(ctx, key, data)
}

func (m *wave42CountingMailbox) PutIfMatch(ctx context.Context, key string, data []byte, expectedETag string) (string, error) {
	m.putCount.Add(1)
	return m.MemoryMailbox.PutIfMatch(ctx, key, data, expectedETag)
}

func (m *wave42CountingMailbox) PutWithOptions(ctx context.Context, key string, data []byte, expectedETag string, checkCAS bool, opts mailbox.PutOptions) (string, error) {
	m.putCount.Add(1)
	return m.MemoryMailbox.PutWithOptions(ctx, key, data, expectedETag, checkCAS, opts)
}

func (m *wave42CountingMailbox) resetCounts() {
	m.getCount.Store(0)
	m.putCount.Store(0)
}

func TestWave42WorkerLeaseLocalShortCircuitAndDirectRenew(t *testing.T) {
	ctx := context.Background()
	stLeader, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open leader: %v", err)
	}
	defer stLeader.Close()
	stStandby, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open standby: %v", err)
	}
	defer stStandby.Close()

	mb := newWave42CountingMailbox()
	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	const (
		spaceID   = "space_wave42_lease"
		leaderID  = "host_leader"
		standbyID = "host_standby"
		epoch     = 1
	)
	epochKey := make([]byte, 32)
	_, _ = rand.Read(epochKey)
	sub, err := DeriveEpochSubkeys(epochKey, spaceID, epoch)
	if err != nil {
		t.Fatalf("DeriveEpochSubkeys: %v", err)
	}

	newEng := func(st *store.Store, hostID, hostName string) *Engine {
		e := NewEngine(EngineOptions{Store: st, NowFunc: nowFn})
		t.Cleanup(func() { e.Close() })
		e.mu.Lock()
		e.enabled = true
		e.hostID = hostID
		e.hostName = hostName
		e.mb = mb
		e.epochKey = epochKey
		e.subkeys = sub
		e.clock = NewClock(hostID, nowFn)
		e.leases = e.newLeaseManager(mb, spaceID, epoch, hostID, hostName, sub, e.clock)
		e.meta = &domain.SyncSpaceMeta{SpaceID: spaceID, HostID: hostID, GroupEpoch: epoch}
		e.mu.Unlock()
		return e
	}

	leader := newEng(stLeader, leaderID, "Leader-PC")
	standby := newEng(stStandby, standbyID, "Standby-PC")

	const pollLease = "worker:yunxiao_poll"
	const leaseTTL = 5 * time.Minute

	// 1. Leader initial AcquireLease + 9 repeat calls within TTL:
	//    ONLY 1 initial Acquire (1 GET + 1 PUT) and 0 HTTP requests for the next 9 calls!
	mb.resetCounts()
	firstTok, ok, err := leader.AcquireLease(ctx, pollLease, "run-1", leaseTTL)
	if err != nil || !ok || firstTok == nil {
		t.Fatalf("initial AcquireLease failed: tok=%+v ok=%v err=%v", firstTok, ok, err)
	}
	if gets, puts := mb.getCount.Load(), mb.putCount.Load(); gets != 1 || puts != 1 {
		t.Fatalf("initial AcquireLease expected 1 GET + 1 PUT, got gets=%d puts=%d", gets, puts)
	}

	mb.resetCounts()
	for i := 0; i < 9; i++ {
		advance(10 * time.Second) // total +90s, well outside the 30s renew margin
		tok, ok, err := leader.AcquireLease(ctx, pollLease, "run-1", leaseTTL)
		if err != nil || !ok || tok == nil {
			t.Fatalf("short-circuit call #%d failed: tok=%+v ok=%v err=%v", i+2, tok, ok, err)
		}
		if tok.ClaimID != firstTok.ClaimID || tok.ExpiresAtMs != firstTok.ExpiresAtMs || tok.ETag != firstTok.ETag {
			t.Fatalf("short-circuit call #%d token mismatch: got %+v want %+v", i+2, tok, firstTok)
		}
	}
	if gets, puts := mb.getCount.Load(), mb.putCount.Load(); gets != 0 || puts != 0 {
		t.Fatalf("9 short-circuit calls must make 0 HTTP requests, got gets=%d puts=%d", gets, puts)
	}

	// 2. Advance clock to within < 30s of expiry (+3m10s more -> total +4m40s, 20s remaining):
	//    Verify direct Renew fast path (1 PUT If-Match, 0 GET!).
	advance(3*time.Minute + 10*time.Second)
	mb.resetCounts()
	renewedTok, ok, err := leader.AcquireLease(ctx, pollLease, "run-1", leaseTTL)
	if err != nil || !ok || renewedTok == nil {
		t.Fatalf("direct Renew AcquireLease failed: tok=%+v ok=%v err=%v", renewedTok, ok, err)
	}
	if gets, puts := mb.getCount.Load(), mb.putCount.Load(); gets != 0 || puts != 1 {
		t.Fatalf("direct Renew expected 0 GET + 1 PUT, got gets=%d puts=%d", gets, puts)
	}
	if renewedTok.ExpiresAtMs <= firstTok.ExpiresAtMs || renewedTok.ETag == firstTok.ETag {
		t.Fatalf("direct Renew did not extend lease: old=%+v new=%+v", firstTok, renewedTok)
	}

	// Immediately after direct Renew, local short-circuit works again (0 HTTP).
	mb.resetCounts()
	if tok, ok, err := leader.AcquireLease(ctx, pollLease, "run-1", leaseTTL); err != nil || !ok || tok == nil {
		t.Fatalf("post-renew short-circuit failed: tok=%+v ok=%v err=%v", tok, ok, err)
	}
	if gets, puts := mb.getCount.Load(), mb.putCount.Load(); gets != 0 || puts != 0 {
		t.Fatalf("post-renew short-circuit expected 0 HTTP, got gets=%d puts=%d", gets, puts)
	}

	// 3. Direct Renew failure (412 ETag mismatch) must cleanly fall through to lm.Acquire.
	advance(4*time.Minute + 40*time.Second) // 20s remaining again
	leader.mu.Lock()
	leader.heldLeases[pollLease].ETag = "stale-etag-forcing-412"
	leader.mu.Unlock()
	mb.resetCounts()
	reacquiredTok, ok, err := leader.AcquireLease(ctx, pollLease, "run-1", leaseTTL)
	if err != nil || !ok || reacquiredTok == nil {
		t.Fatalf("412 fallback AcquireLease failed: tok=%+v ok=%v err=%v", reacquiredTok, ok, err)
	}
	// 1 failed Renew PUT + 1 Acquire GET + 1 Acquire PUT = 1 GET, 2 PUTs.
	if gets, puts := mb.getCount.Load(), mb.putCount.Load(); gets != 1 || puts != 2 {
		t.Fatalf("412 fallback expected 1 GET + 2 PUTs, got gets=%d puts=%d", gets, puts)
	}

	// 4. Standby hitting LeaseHeldError on worker:yunxiao_poll (5m TTL) caches until actual expiry:
	//    0 extra GETs at +60s and +180s, then immediate takeover at +5m expiry!
	mb.resetCounts()
	if _, ok, err := standby.AcquireLease(ctx, pollLease, "", leaseTTL); ok || err == nil {
		t.Fatalf("standby initial AcquireLease should be held: ok=%v err=%v", ok, err)
	}
	if gets, puts := mb.getCount.Load(), mb.putCount.Load(); gets != 1 || puts != 0 {
		t.Fatalf("standby initial held check expected 1 GET + 0 PUT, got gets=%d puts=%d", gets, puts)
	}

	mb.resetCounts()
	advance(60 * time.Second)
	if _, ok, err := standby.AcquireLease(ctx, pollLease, "", leaseTTL); ok || err == nil {
		t.Fatalf("standby at +60s should still be cached-held: ok=%v err=%v", ok, err)
	}
	advance(120 * time.Second) // total +180s
	if _, ok, err := standby.AcquireLease(ctx, pollLease, "", leaseTTL); ok || err == nil {
		t.Fatalf("standby at +180s should still be cached-held: ok=%v err=%v", ok, err)
	}
	if gets, puts := mb.getCount.Load(), mb.putCount.Load(); gets != 0 || puts != 0 {
		t.Fatalf("standby cached polling lease at +60s/+180s expected 0 HTTP, got gets=%d puts=%d", gets, puts)
	}

	// Advance remaining 120s to exact 5m natural expiry -> standby wakes and acquires immediately!
	advance(120 * time.Second) // total +300s == 5m
	mb.resetCounts()
	takeoverTok, ok, err := standby.AcquireLease(ctx, pollLease, "", leaseTTL)
	if err != nil || !ok || takeoverTok == nil {
		t.Fatalf("standby takeover at expiry failed: tok=%+v ok=%v err=%v", takeoverTok, ok, err)
	}
	if gets, puts := mb.getCount.Load(), mb.putCount.Load(); gets != 1 || puts != 1 {
		t.Fatalf("standby takeover at expiry expected 1 GET + 1 PUT, got gets=%d puts=%d", gets, puts)
	}

	// 5. Standby on worker:dingtalk_intake MUST retain the 45s recheck cap for fast failover!
	const intakeLease = "worker:dingtalk_intake"
	intakeTok, ok, err := leader.AcquireLease(ctx, intakeLease, "intake-1", leaseTTL)
	if err != nil || !ok || intakeTok == nil {
		t.Fatalf("leader acquire dingtalk_intake failed: tok=%+v ok=%v err=%v", intakeTok, ok, err)
	}

	mb.resetCounts()
	if _, ok, err := standby.AcquireLease(ctx, intakeLease, "", leaseTTL); ok || err == nil {
		t.Fatalf("standby initial dingtalk_intake should be held: ok=%v err=%v", ok, err)
	}
	if gets := mb.getCount.Load(); gets != 1 {
		t.Fatalf("standby initial dingtalk_intake expected 1 GET, got %d", gets)
	}

	// At +30s (< 45s cap): still cached (0 HTTP).
	advance(30 * time.Second)
	mb.resetCounts()
	if _, ok, err := standby.AcquireLease(ctx, intakeLease, "", leaseTTL); ok || err == nil {
		t.Fatalf("standby dingtalk_intake at +30s should be cached-held: ok=%v err=%v", ok, err)
	}
	if gets := mb.getCount.Load(); gets != 0 {
		t.Fatalf("standby dingtalk_intake at +30s expected 0 GET, got %d", gets)
	}

	// Leader stops & early-releases dingtalk_intake; at +46s (> 45s cap, well before 5m TTL) standby rechecks and takes over!
	if err := leader.ReleaseLease(ctx, intakeTok); err != nil {
		t.Fatalf("leader ReleaseLease dingtalk_intake: %v", err)
	}
	advance(16 * time.Second) // total +46s
	mb.resetCounts()
	intakeTakeover, ok, err := standby.AcquireLease(ctx, intakeLease, "", leaseTTL)
	if err != nil || !ok || intakeTakeover == nil {
		t.Fatalf("standby dingtalk_intake fast failover at +46s failed: tok=%+v ok=%v err=%v", intakeTakeover, ok, err)
	}
	if gets, puts := mb.getCount.Load(), mb.putCount.Load(); gets != 1 || puts != 1 {
		t.Fatalf("standby dingtalk_intake failover expected 1 GET + 1 PUT, got gets=%d puts=%d", gets, puts)
	}
}

func TestWave42PullRemoteHostsSingleRequestFallbackAndTargetedWSWake(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	mb := newTrackingIncrementalMailbox()
	var clockMu sync.Mutex
	curNow := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		curNow = curNow.Add(d)
		clockMu.Unlock()
	}

	const (
		spaceID = "space_wave42_pull"
		selfID  = "host-A"
		peerB   = "host-B"
		peerC   = "host-C"
		epoch   = 1
	)
	epochKey := make([]byte, 32)
	_, _ = rand.Read(epochKey)
	sub, err := DeriveEpochSubkeys(epochKey, spaceID, epoch)
	if err != nil {
		t.Fatalf("DeriveEpochSubkeys: %v", err)
	}

	eng := NewEngine(EngineOptions{
		Store:   st,
		NowFunc: nowFn,
	})
	defer eng.Close()
	eng.mu.Lock()
	eng.enabled = true
	eng.hostID = selfID
	eng.hostName = "Host-A"
	eng.mb = mb
	eng.epochKey = epochKey
	eng.subkeys = sub
	eng.clock = NewClock(selfID, nowFn)
	eng.leases = eng.newLeaseManager(mb, spaceID, epoch, selfID, "Host-A", sub, eng.clock)
	eng.meta = &domain.SyncSpaceMeta{
		SpaceID:          spaceID,
		HostID:           selfID,
		GroupEpoch:       epoch,
		LastCompactionAt: &curNow,
	}
	eng.group = &domain.SyncSpaceGroup{
		SpaceID: spaceID,
		Epoch:   epoch,
		Members: []domain.SyncGroupMember{
			{HostID: selfID, HostName: "Host-A", Role: domain.SyncRoleDesktopAdmin},
			{HostID: peerB, HostName: "Host-B", Role: domain.SyncRoleDesktopAdmin},
			{HostID: peerC, HostName: "Host-C", Role: domain.SyncRoleDesktopAdmin},
		},
	}
	eng.groupETag = "etag-group-1"
	eng.wsConnected = true
	eng.lastGroupCheckAt = curNow
	eng.lastMigrationCheckAt = curNow
	eng.lastCompactionAt = curNow
	eng.lastGCAt = curNow
	eng.mu.Unlock()

	// Verify WS-connected poll interval (180s) & instant drop back to 10s on WS disconnect.
	if got := eng.currentPollInterval(); got != 180*time.Second {
		t.Fatalf("wsConnected=true currentPollInterval expected 180s, got %v", got)
	}
	eng.mu.Lock()
	eng.wsConnected = false
	eng.mu.Unlock()
	if got := eng.currentPollInterval(); got != 10*time.Second {
		t.Fatalf("wsConnected=false currentPollInterval expected 10s, got %v", got)
	}
	eng.mu.Lock()
	eng.wsConnected = true
	eng.mu.Unlock()

	clockB := NewClock(peerB, nowFn)
	clockC := NewClock(peerC, nowFn)
	putPeerOp := func(peerID string, clk *Clock, seq int, syncKey, title string) string {
		t.Helper()
		hlc := clk.Next()
		key := fmt.Sprintf("hosts/%s/ops/%016x_%04d.enc", peerID, uint64(nowFn().UnixMilli()), seq)
		val, _ := json.Marshal(title)
		env := OpChunkEnvelope{
			ProtocolMajor: domain.SyncProtocolMajor,
			ProtocolMinor: domain.SyncProtocolMinor,
			Kind:          "ops",
			SpaceID:       spaceID,
			Epoch:         epoch,
			HostID:        peerID,
			CreatedAt:     nowFn(),
			Ops: []domain.SyncOp{
				{
					OpID:       fmt.Sprintf("op_%s_%d", peerID, seq),
					HLC:        hlc,
					HostID:     peerID,
					EntityType: "task",
					EntityKey:  syncKey,
					Field:      "title",
					OpKind:     "set",
					ValueJSON:  string(val),
				},
			},
		}
		ct, cErr := eng.encryptChunk(sub.OpsKey, spaceID, epoch, peerID, key, env)
		if cErr != nil {
			t.Fatalf("encryptChunk: %v", cErr)
		}
		if _, pErr := mb.Put(ctx, key, ct); pErr != nil {
			t.Fatalf("mb.Put %s: %v", key, pErr)
		}
		return key
	}

	chunkB1 := putPeerOp(peerB, clockB, 1, "local:task_b_1", "b-v1")
	_ = putPeerOp(peerC, clockC, 1, "local:task_c_1", "c-v1")

	// 1. Initial SyncOnce performs full hosts/ discovery and seeds cursors + ETag + profile.
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("initial SyncOnce failed: %v", err)
	}

	// 2. Idle fallback SyncOnce (wsConnected=true, 2 peers, no WS wake):
	//    MUST make ONLY 1 List("hosts/") returning 304 Not Modified (0 Gets), instead of 4 per-peer ops/snapshots calls!
	advance(30 * time.Second)
	mb.resetRecords()
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("idle fallback SyncOnce failed: %v", err)
	}
	fallbackCalls := mb.snapshotListCalls()
	if len(fallbackCalls) != 1 {
		t.Fatalf("idle fallback SyncOnce expected 1 List(\"hosts/\") call, got %d: %+v", len(fallbackCalls), fallbackCalls)
	}
	if fallbackCalls[0].prefix != "hosts/" || !fallbackCalls[0].notModified {
		t.Fatalf("idle fallback SyncOnce expected single hosts/ 304 Not Modified, got %+v", fallbackCalls[0])
	}
	if gets := mb.getCount.Load(); gets != 0 {
		t.Fatalf("idle fallback SyncOnce expected 0 Get calls on 304, got %d", gets)
	}

	// 3. Targeted WS wake for host-B ops/:
	//    MUST query ONLY hosts/host-B/ops/ (1 list request, never touching host-C or snapshots/) and apply op immediately!
	advance(5 * time.Second)
	chunkB2 := putPeerOp(peerB, clockB, 2, "local:task_b_1", "b-v2-wswake")
	eng.handleWakeEvent(mailbox.WakeEvent{
		Type:    "wake",
		SpaceID: spaceID,
		HostID:  peerB,
		Key:     chunkB2,
		TsMs:    nowFn().UnixMilli(),
	})

	mb.resetRecords()
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("WS-wake SyncOnce failed: %v", err)
	}
	wakeCalls := mb.snapshotListCalls()
	if len(wakeCalls) != 1 {
		t.Fatalf("targeted WS-wake SyncOnce expected 1 list call (hosts/host-B/ops/), got %d: %+v", len(wakeCalls), wakeCalls)
	}
	if wakeCalls[0].prefix != "hosts/"+peerB+"/ops/" || wakeCalls[0].after != chunkB1 {
		t.Fatalf("targeted WS-wake expected prefix=hosts/%s/ops/ after=%s, got %+v", peerB, chunkB1, wakeCalls[0])
	}
	for _, c := range wakeCalls {
		if strings.Contains(c.prefix, peerC) || strings.Contains(c.prefix, "/snapshots/") {
			t.Fatalf("targeted WS-wake must not touch host-C or snapshots/, got %+v", wakeCalls)
		}
	}

	tid, err := st.ResolveTaskIDBySyncKey(ctx, "local:task_b_1")
	if err != nil || tid == "" {
		t.Fatalf("ResolveTaskIDBySyncKey: id=%q err=%v", tid, err)
	}
	task, err := st.GetTask(ctx, tid)
	if err != nil || task == nil || task.Title != "b-v2-wswake" {
		t.Fatalf("expected task title immediately updated to b-v2-wswake, got task=%+v err=%v", task, err)
	}

	// 4. Targeted WS wake for host-B snapshots/ includes host-B/snapshots/ while still never touching host-C.
	eng.handleWakeEvent(mailbox.WakeEvent{
		Type:    "wake",
		SpaceID: spaceID,
		HostID:  peerB,
		Key:     "hosts/" + peerB + "/snapshots/snap_001.enc",
		TsMs:    nowFn().UnixMilli(),
	})
	mb.resetRecords()
	if _, err := eng.pullRemoteHosts(ctx); err != nil {
		t.Fatalf("snapshot WS-wake pullRemoteHosts failed: %v", err)
	}
	snapWakeCalls := mb.snapshotListCalls()
	if len(snapWakeCalls) != 2 || snapWakeCalls[0].prefix != "hosts/"+peerB+"/ops/" || snapWakeCalls[1].prefix != "hosts/"+peerB+"/snapshots/" {
		t.Fatalf("snapshot WS-wake expected ops/ + snapshots/ for %s only, got %+v", peerB, snapWakeCalls)
	}
}
