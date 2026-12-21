package sync

import (
	"context"
	"crypto/ed25519"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

type wave48CountingMailbox struct {
	mailbox.SyncMailbox
	gets    atomic.Int64
	puts    atomic.Int64
	deletes atomic.Int64
}

func (m *wave48CountingMailbox) Get(ctx context.Context, key string) ([]byte, string, error) {
	m.gets.Add(1)
	return m.SyncMailbox.Get(ctx, key)
}

func (m *wave48CountingMailbox) Put(ctx context.Context, key string, data []byte) (string, error) {
	m.puts.Add(1)
	return m.SyncMailbox.Put(ctx, key, data)
}

func (m *wave48CountingMailbox) PutIfMatch(ctx context.Context, key string, data []byte, expectedETag string) (string, error) {
	m.puts.Add(1)
	return m.SyncMailbox.PutIfMatch(ctx, key, data, expectedETag)
}

func (m *wave48CountingMailbox) Delete(ctx context.Context, key string, expectedETag string) error {
	m.deletes.Add(1)
	return m.SyncMailbox.Delete(ctx, key, expectedETag)
}

func (m *wave48CountingMailbox) resetCounters() {
	m.gets.Store(0)
	m.puts.Store(0)
	m.deletes.Store(0)
}

func setupWave48TwoDesktopSpace(t *testing.T, nowPtr *time.Time) (engA, engB *Engine, mb *wave48CountingMailbox, mobileHostID string) {
	t.Helper()
	ctx := context.Background()
	rawMB := mailbox.NewMemoryMailbox(true)
	mb = &wave48CountingMailbox{SyncMailbox: rawMB}

	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return mb, nil
	}
	nowFn := func() time.Time { return *nowPtr }

	stA, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open A: %v", err)
	}
	t.Cleanup(func() { _ = stA.Close() })

	engA = NewEngine(EngineOptions{
		Store:          stA,
		MailboxFactory: factory,
		NowFunc:        nowFn,
	})
	t.Cleanup(engA.Close)
	if err := engA.Init(ctx); err != nil {
		t.Fatalf("engA.Init: %v", err)
	}
	if _, _, err := engA.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://wave48-relay.local",
	}); err != nil {
		t.Fatalf("engA.CreateSpace: %v", err)
	}

	stB, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open B: %v", err)
	}
	t.Cleanup(func() { _ = stB.Close() })

	engB = NewEngine(EngineOptions{
		Store:          stB,
		MailboxFactory: factory,
		NowFunc:        nowFn,
	})
	t.Cleanup(engB.Close)
	if err := engB.Init(ctx); err != nil {
		t.Fatalf("engB.Init: %v", err)
	}
	if err := engB.ensureHostIdentity(ctx); err != nil {
		t.Fatalf("engB.ensureHostIdentity: %v", err)
	}
	engB.mu.RLock()
	bMember := domain.SyncGroupMember{
		HostID:       engB.hostID,
		HostName:     "Desktop-B",
		Role:         domain.SyncRoleDesktopAdmin,
		PubKey:       connectproto.EncodeB64(engB.hostPub),
		X25519PubKey: connectproto.EncodeB64(engB.hostXPriv.PublicKey().Bytes()),
	}
	engB.mu.RUnlock()
	if _, err := engA.ApproveJoinMember(ctx, bMember); err != nil {
		t.Fatalf("engA.ApproveJoinMember desktop B: %v", err)
	}

	// Add a mobile member to the space for validation testing.
	mobPub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("GenerateKey mobile: %v", err)
	}
	mobileHostID = "host-mobile-phone-1"
	mobMember := domain.SyncGroupMember{
		HostID:   mobileHostID,
		HostName: "iPhone",
		Role:     domain.SyncRoleMobileClient,
		PubKey:   connectproto.EncodeB64(mobPub),
	}
	if _, err := engA.ApproveJoinMember(ctx, mobMember); err != nil {
		t.Fatalf("engA.ApproveJoinMember mobile: %v", err)
	}

	pairSess, err := engA.StartPairing(ctx)
	if err != nil {
		t.Fatalf("engA.StartPairing: %v", err)
	}
	if _, err := engB.JoinSpace(ctx, pairSess.PairURI, "merge"); err != nil {
		t.Fatalf("engB.JoinSpace: %v", err)
	}

	// Sync profiles in both directions so engA and engB see each other online.
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA initial SyncOnce: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB initial SyncOnce: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA second SyncOnce: %v", err)
	}
	return engA, engB, mb, mobileHostID
}

func TestWave48SetPreferredExecHostValidationAndStatus(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	engA, engB, _, mobileHostID := setupWave48TwoDesktopSpace(t, &now)
	hostA := engA.SelfHostID()
	hostB := engB.SelfHostID()

	// Mobile member must be rejected.
	if _, err := engA.SetPreferredExecHost(ctx, mobileHostID); err == nil || !strings.Contains(err.Error(), "移动端不能设为优先执行主机") {
		t.Fatalf("expected mobile rejection error, got %v", err)
	}

	// Unknown member must be rejected.
	if _, err := engA.SetPreferredExecHost(ctx, "host-nonexistent"); err == nil || !strings.Contains(err.Error(), "not found in space") {
		t.Fatalf("expected unknown member error, got %v", err)
	}

	// Setting self (even with different casing and surrounding spaces) canonicalizes and marks online.
	stA, err := engA.SetPreferredExecHost(ctx, "  "+strings.ToUpper(hostA)+"  ")
	if err != nil {
		t.Fatalf("SetPreferredExecHost self: %v", err)
	}
	if stA.PreferredExecHostID != hostA || !stA.PreferredExecHostOnline {
		t.Fatalf("expected PreferredExecHostID=%q online=true, got id=%q online=%v", hostA, stA.PreferredExecHostID, stA.PreferredExecHostOnline)
	}
	if pref, deferExec := engA.ShouldDeferToPreferredHost(ctx); deferExec || pref != "" {
		t.Fatalf("self preferred host must not defer, got pref=%q defer=%v", pref, deferExec)
	}

	// Sync A -> B and verify B sees A as preferred & online, and defers to A.
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA SyncOnce: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB SyncOnce: %v", err)
	}
	stB := engB.Status(ctx)
	if stB.PreferredExecHostID != hostA || !stB.PreferredExecHostOnline {
		t.Fatalf("expected B Status PreferredExecHostID=%q online=true, got id=%q online=%v", hostA, stB.PreferredExecHostID, stB.PreferredExecHostOnline)
	}
	if pref, deferExec := engB.ShouldDeferToPreferredHost(ctx); !deferExec || pref != hostA {
		t.Fatalf("expected B to defer to %q, got pref=%q defer=%v", hostA, pref, deferExec)
	}

	// Advance clock past peerOnlineWindow -> hostA appears offline to B -> automatic failover!
	now = now.Add(peerOnlineWindow + time.Minute)
	stBOffline := engB.Status(ctx)
	if stBOffline.PreferredExecHostID != hostA || stBOffline.PreferredExecHostOnline {
		t.Fatalf("expected B Status PreferredExecHostID=%q online=false after timeout, got id=%q online=%v", hostA, stBOffline.PreferredExecHostID, stBOffline.PreferredExecHostOnline)
	}
	if pref, deferExec := engB.ShouldDeferToPreferredHost(ctx); deferExec || pref != "" {
		t.Fatalf("expected B failover (defer=false) when preferred host offline, got pref=%q defer=%v", pref, deferExec)
	}

	// Setting preferred host to B and clearing back to empty works cleanly.
	stBSet, err := engB.SetPreferredExecHost(ctx, hostB)
	if err != nil {
		t.Fatalf("SetPreferredExecHost B: %v", err)
	}
	if stBSet.PreferredExecHostID != hostB || !stBSet.PreferredExecHostOnline {
		t.Fatalf("expected PreferredExecHostID=%q online=true, got id=%q online=%v", hostB, stBSet.PreferredExecHostID, stBSet.PreferredExecHostOnline)
	}
	stClear, err := engB.SetPreferredExecHost(ctx, "")
	if err != nil {
		t.Fatalf("SetPreferredExecHost clear: %v", err)
	}
	if stClear.PreferredExecHostID != "" || stClear.PreferredExecHostOnline {
		t.Fatalf("expected cleared preferred host, got id=%q online=%v", stClear.PreferredExecHostID, stClear.PreferredExecHostOnline)
	}
}

func TestWave48PreferredHostLeasesFailoverAndHandback(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC)
	engA, engB, mb, _ := setupWave48TwoDesktopSpace(t, &now)
	hostA := engA.SelfHostID()

	// Configure hostA as preferred and sync to engB.
	if _, err := engA.SetPreferredExecHost(ctx, hostA); err != nil {
		t.Fatalf("SetPreferredExecHost hostA: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("engA SyncOnce: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("engB SyncOnce: %v", err)
	}

	// 1. While hostA is online: engB must defer worker:* and auto:* with 0 mailbox HTTP calls.
	mb.resetCounters()
	tok, ok, err := engB.AcquireLease(ctx, "worker:dingtalk_intake", "run-b-1", 2*time.Minute)
	var prefErr *LeasePreferredHostError
	if ok || tok != nil || !errors.As(err, &prefErr) || prefErr.PreferredHostID != hostA {
		t.Fatalf("expected worker:* LeasePreferredHostError(%s), got tok=%v ok=%v err=%v", hostA, tok, ok, err)
	}
	tok, ok, err = engB.AcquireLease(ctx, "auto:code_review", "run-b-2", 2*time.Minute)
	prefErr = nil
	if ok || tok != nil || !errors.As(err, &prefErr) || prefErr.PreferredHostID != hostA {
		t.Fatalf("expected auto:* LeasePreferredHostError(%s), got tok=%v ok=%v err=%v", hostA, tok, ok, err)
	}
	if mb.gets.Load() != 0 || mb.puts.Load() != 0 || mb.deletes.Load() != 0 {
		t.Fatalf("expected 0 mailbox requests when deferring unheld leases, got gets=%d puts=%d deletes=%d", mb.gets.Load(), mb.puts.Load(), mb.deletes.Load())
	}

	// task:* and cr:* leases are NOT blocked by preferred-host deferral.
	taskTok, ok, err := engB.AcquireLease(ctx, "task:user-manual-1", "run-task-1", 2*time.Minute)
	if err != nil || !ok || taskTok == nil {
		t.Fatalf("expected task:* AcquireLease to succeed on non-preferred host, got tok=%v ok=%v err=%v", taskTok, ok, err)
	}
	crTok, ok, err := engB.AcquireLease(ctx, "cr:pr-42", "run-cr-1", 2*time.Minute)
	if err != nil || !ok || crTok == nil {
		t.Fatalf("expected cr:* AcquireLease to succeed on non-preferred host, got tok=%v ok=%v err=%v", crTok, ok, err)
	}

	// 2. HostA goes offline (heartbeat stale) -> engB fails over and acquires worker:* leases.
	now = now.Add(peerOnlineWindow + 30*time.Second)
	workerTok1, ok, err := engB.AcquireLease(ctx, "worker:dingtalk_intake", "run-b-failover-1", 2*time.Minute)
	if err != nil || !ok || workerTok1 == nil {
		t.Fatalf("expected failover worker:dingtalk_intake AcquireLease to succeed, got tok=%v ok=%v err=%v", workerTok1, ok, err)
	}
	workerTok2, ok, err := engB.AcquireLease(ctx, "worker:yunxiao_sync", "run-b-failover-2", 2*time.Minute)
	if err != nil || !ok || workerTok2 == nil {
		t.Fatalf("expected failover worker:yunxiao_sync AcquireLease to succeed, got tok=%v ok=%v err=%v", workerTok2, ok, err)
	}

	// 3. HostA comes back online -> engB yields worker:* leases smoothly on RenewLease and AcquireLease!
	engB.mu.Lock()
	pA := engB.peers[hostA]
	pA.Online = true
	pA.LastHeartbeat = now
	engB.peers[hostA] = pA
	engB.mu.Unlock()

	// RenewLease on worker:* yields and releases mailbox object so engA claims it immediately.
	rErr := engB.RenewLease(ctx, workerTok1, 2*time.Minute)
	prefErr = nil
	if !errors.As(rErr, &prefErr) || prefErr.PreferredHostID != hostA {
		t.Fatalf("expected RenewLease(worker:*) LeasePreferredHostError(%s), got %v", hostA, rErr)
	}
	if engB.IsLeaseHeldBySelf("worker:dingtalk_intake") {
		t.Fatalf("expected worker:dingtalk_intake removed from engB heldLeases after handback")
	}
	aTok1, aOK1, aErr1 := engA.AcquireLease(ctx, "worker:dingtalk_intake", "run-a-reclaim-1", 2*time.Minute)
	if aErr1 != nil || !aOK1 || aTok1 == nil {
		t.Fatalf("expected engA to immediately claim released worker:dingtalk_intake, got tok=%v ok=%v err=%v", aTok1, aOK1, aErr1)
	}

	// AcquireLease on an already-held worker:* on engB also releases and hands back immediately.
	_, ok2, err2 := engB.AcquireLease(ctx, "worker:yunxiao_sync", "run-b-repeat", 2*time.Minute)
	prefErr = nil
	if ok2 || !errors.As(err2, &prefErr) || prefErr.PreferredHostID != hostA {
		t.Fatalf("expected AcquireLease(held worker:*) LeasePreferredHostError(%s), got ok=%v err=%v", hostA, ok2, err2)
	}
	if engB.IsLeaseHeldBySelf("worker:yunxiao_sync") {
		t.Fatalf("expected worker:yunxiao_sync removed from engB heldLeases after AcquireLease handback")
	}
	aTok2, aOK2, aErr2 := engA.AcquireLease(ctx, "worker:yunxiao_sync", "run-a-reclaim-2", 2*time.Minute)
	if aErr2 != nil || !aOK2 || aTok2 == nil {
		t.Fatalf("expected engA to immediately claim released worker:yunxiao_sync, got tok=%v ok=%v err=%v", aTok2, aOK2, aErr2)
	}

	// 4. RenewLease on in-flight task:* and cr:* MUST remain completely unaffected!
	if err := engB.RenewLease(ctx, taskTok, 2*time.Minute); err != nil {
		t.Fatalf("expected RenewLease(task:*) to stay unaffected while preferred host is online, got %v", err)
	}
	if err := engB.RenewLease(ctx, crTok, 2*time.Minute); err != nil {
		t.Fatalf("expected RenewLease(cr:*) to stay unaffected while preferred host is online, got %v", err)
	}
}

func TestWave48SetPreferredExecHostReleasesWorkerLeasesOnly(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	engA, engB, _, _ := setupWave48TwoDesktopSpace(t, &now)
	hostB := engB.SelfHostID()

	// Host A holds a worker lease, a task lease, and a cr lease.
	if tok, ok, err := engA.AcquireLease(ctx, "worker:blob_gc", "run-a-w", 2*time.Minute); err != nil || !ok || tok == nil {
		t.Fatalf("AcquireLease worker: %v %v %v", tok, ok, err)
	}
	if tok, ok, err := engA.AcquireLease(ctx, "task:in-flight-a", "run-a-t", 2*time.Minute); err != nil || !ok || tok == nil {
		t.Fatalf("AcquireLease task: %v %v %v", tok, ok, err)
	}
	if tok, ok, err := engA.AcquireLease(ctx, "cr:in-flight-a", "run-a-c", 2*time.Minute); err != nil || !ok || tok == nil {
		t.Fatalf("AcquireLease cr: %v %v %v", tok, ok, err)
	}

	// Switch preferred host to online hostB on engA -> engA releases worker:* but keeps task:* and cr:*.
	if _, err := engA.SetPreferredExecHost(ctx, hostB); err != nil {
		t.Fatalf("SetPreferredExecHost hostB: %v", err)
	}
	if engA.IsLeaseHeldBySelf("worker:blob_gc") {
		t.Fatalf("expected worker:blob_gc released from engA heldLeases")
	}
	if !engA.IsLeaseHeldBySelf("task:in-flight-a") {
		t.Fatalf("expected task:in-flight-a kept in engA heldLeases")
	}
	if !engA.IsLeaseHeldBySelf("cr:in-flight-a") {
		t.Fatalf("expected cr:in-flight-a kept in engA heldLeases")
	}

	// Wait briefly for async 5s-bounded mailbox release goroutine to finish, then confirm engB claims worker:blob_gc.
	deadline := time.Now().Add(2 * time.Second)
	for {
		tok, ok, err := engB.AcquireLease(ctx, "worker:blob_gc", "run-b-claim", 2*time.Minute)
		if err == nil && ok && tok != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected engB to claim released worker:blob_gc within deadline, last err=%v", err)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestWave48RevokeMemberAutoClearsPreferredExecHost(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)
	engA, engB, _, _ := setupWave48TwoDesktopSpace(t, &now)
	hostB := engB.SelfHostID()

	stBefore, err := engA.SetPreferredExecHost(ctx, hostB)
	if err != nil {
		t.Fatalf("SetPreferredExecHost hostB: %v", err)
	}
	if stBefore.PreferredExecHostID != hostB {
		t.Fatalf("expected PreferredExecHostID=%q before revoke, got %q", hostB, stBefore.PreferredExecHostID)
	}

	stAfter, err := engA.RevokeMember(ctx, hostB)
	if err != nil {
		t.Fatalf("RevokeMember hostB: %v", err)
	}
	if stAfter.PreferredExecHostID != "" || stAfter.PreferredExecHostOnline {
		t.Fatalf("expected PreferredExecHostID auto-cleared after revoking %q, got id=%q online=%v", hostB, stAfter.PreferredExecHostID, stAfter.PreferredExecHostOnline)
	}
	cfg, err := engA.store.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings after revoke: %v", err)
	}
	if cfg.SyncPreferredExecHostID != "" {
		t.Fatalf("expected persisted SyncPreferredExecHostID cleared after revoke, got %q", cfg.SyncPreferredExecHostID)
	}
}

func TestWave48ManualCompactAndGCNowSucceedsOnNonPreferredHost(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	engA, engB, _, _ := setupWave48TwoDesktopSpace(t, &now)
	hostB := engB.SelfHostID()

	// Set online hostB as preferred execution host on engA.
	if _, err := engA.SetPreferredExecHost(ctx, hostB); err != nil {
		t.Fatalf("SetPreferredExecHost hostB: %v", err)
	}

	// Background automatic GC on non-preferred engA must quietly defer without returning an error.
	autoRan, autoErr := engA.runOrphanBlobGCWithCutoff(ctx, 1*time.Hour, true)
	if autoErr != nil || autoRan {
		t.Fatalf("expected automatic GC on non-preferred host to quietly defer (ran=false, err=nil), got ran=%v err=%v", autoRan, autoErr)
	}

	// Explicit manual CompactAndGCNow on non-preferred engA MUST succeed and NOT fail with LeasePreferredHostError!
	report, err := engA.CompactAndGCNow(ctx)
	if err != nil {
		t.Fatalf("expected manual CompactAndGCNow to succeed on non-preferred host, got err=%v", err)
	}
	if skipped, _ := report["gcSkipped"].(bool); skipped {
		t.Fatalf("expected manual CompactAndGCNow to run blob GC rather than skip, got report=%+v", report)
	}
}
