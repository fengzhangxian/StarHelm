package sync

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"starhelm/internal/connectproto"
	"starhelm/internal/domain"
	"starhelm/internal/store"
	"starhelm/internal/sync/mailbox"
)

func setupWave50ThreeDesktopSpace(t *testing.T, nowPtr *time.Time) (engA, engB, engC *Engine, mb *wave48CountingMailbox, mobileHostID string) {
	t.Helper()
	ctx := context.Background()
	rawMB := mailbox.NewMemoryMailbox(true)
	mb = &wave48CountingMailbox{SyncMailbox: rawMB}

	factory := func(cfg domain.SyncConfig, spaceID string, signerPriv ed25519.PrivateKey) (mailbox.SyncMailbox, error) {
		return mb, nil
	}
	nowFn := func() time.Time { return *nowPtr }

	newDesktop := func() *Engine {
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		t.Cleanup(func() { _ = st.Close() })
		eng := NewEngine(EngineOptions{
			Store:          st,
			MailboxFactory: factory,
			NowFunc:        nowFn,
		})
		t.Cleanup(eng.Close)
		if err := eng.Init(ctx); err != nil {
			t.Fatalf("eng.Init: %v", err)
		}
		return eng
	}

	engA = newDesktop()
	if _, _, err := engA.CreateSpace(ctx, CreateSpaceRequest{
		MailboxKind: domain.SyncMailboxRelay,
		RelayURL:    "http://wave50-relay.local",
	}); err != nil {
		t.Fatalf("engA.CreateSpace: %v", err)
	}

	joinDesktop := func(eng *Engine, name string) {
		if err := eng.ensureHostIdentity(ctx); err != nil {
			t.Fatalf("ensureHostIdentity %s: %v", name, err)
		}
		eng.mu.RLock()
		member := domain.SyncGroupMember{
			HostID:       eng.hostID,
			HostName:     name,
			Role:         domain.SyncRoleDesktopAdmin,
			PubKey:       connectproto.EncodeB64(eng.hostPub),
			X25519PubKey: connectproto.EncodeB64(eng.hostXPriv.PublicKey().Bytes()),
		}
		eng.mu.RUnlock()
		if _, err := engA.ApproveJoinMember(ctx, member); err != nil {
			t.Fatalf("ApproveJoinMember %s: %v", name, err)
		}
		pairSess, err := engA.StartPairing(ctx)
		if err != nil {
			t.Fatalf("StartPairing %s: %v", name, err)
		}
		if _, err := eng.JoinSpace(ctx, pairSess.PairURI, "merge"); err != nil {
			t.Fatalf("JoinSpace %s: %v", name, err)
		}
	}

	engB = newDesktop()
	joinDesktop(engB, "Desktop-B")

	engC = newDesktop()
	joinDesktop(engC, "Desktop-C")

	// Add a mobile client to verify mobile rejection & exclusion.
	mobPub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("GenerateKey mobile: %v", err)
	}
	mobileHostID = "host-mobile-wave50"
	if _, err := engA.ApproveJoinMember(ctx, domain.SyncGroupMember{
		HostID:   mobileHostID,
		HostName: "Phone",
		Role:     domain.SyncRoleMobileClient,
		PubKey:   connectproto.EncodeB64(mobPub),
	}); err != nil {
		t.Fatalf("ApproveJoinMember mobile: %v", err)
	}

	syncAll := func() {
		for _, e := range []*Engine{engA, engB, engC} {
			if err := e.SyncOnce(ctx); err != nil {
				t.Fatalf("SyncOnce %s: %v", e.SelfHostID(), err)
			}
		}
	}
	syncAll()
	syncAll()
	return engA, engB, engC, mb, mobileHostID
}

func syncAllEngines(t *testing.T, ctx context.Context, engines ...*Engine) {
	t.Helper()
	for pass := 0; pass < 2; pass++ {
		for _, e := range engines {
			if err := e.SyncOnce(ctx); err != nil {
				t.Fatalf("SyncOnce %s: %v", e.SelfHostID(), err)
			}
		}
	}
}

func markPeerOffline(target *Engine, peerHostID string, now time.Time) {
	target.mu.Lock()
	defer target.mu.Unlock()
	if p, ok := target.peers[peerHostID]; ok {
		p.Online = false
		p.LastHeartbeat = now.Add(-(peerOnlineWindow + 2*time.Minute))
		target.peers[peerHostID] = p
	}
}

func markPeerOnline(target *Engine, peerHostID string, now time.Time, activeRuns int) {
	target.mu.Lock()
	defer target.mu.Unlock()
	p := target.peers[peerHostID]
	p.HostID = peerHostID
	p.Online = true
	p.LastHeartbeat = now
	p.ActiveRuns = activeRuns
	target.peers[peerHostID] = p
}

func TestWave50AutoAndOrderedCascadingFailover(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	engA, engB, engC, _, mobileHostID := setupWave50ThreeDesktopSpace(t, &now)
	hostA, hostB, hostC := engA.SelfHostID(), engB.SelfHostID(), engC.SelfHostID()

	// Validation: unknown mode, mobile member, unknown member rejected.
	if _, err := engA.SetExecPolicy(ctx, "weighted_invalid", []string{hostA}); err == nil {
		t.Fatalf("expected invalid mode error")
	}
	if _, err := engA.SetExecPolicy(ctx, domain.SyncExecModeOrdered, []string{hostA, mobileHostID}); err == nil || !strings.Contains(err.Error(), "移动端不能设为优先执行主机") {
		t.Fatalf("expected mobile rejection error, got %v", err)
	}
	if _, err := engA.SetExecPolicy(ctx, domain.SyncExecModeOrdered, []string{"host-does-not-exist"}); err == nil || !strings.Contains(err.Error(), "not found in space") {
		t.Fatalf("expected unknown member error, got %v", err)
	}

	// Default mode is auto: 0 deferral on all 3 hosts.
	for _, eng := range []*Engine{engA, engB, engC} {
		st := eng.Status(ctx)
		if st.ExecMode != domain.SyncExecModeAuto || st.ActiveExecHostID != "" {
			t.Fatalf("expected default auto status on %s, got mode=%q active=%q", eng.SelfHostID(), st.ExecMode, st.ActiveExecHostID)
		}
		if target, deferExec := eng.ShouldDeferAutoExecution(ctx, "cr:repo#101"); deferExec || target != "" {
			t.Fatalf("auto mode must not defer on %s, got target=%q defer=%v", eng.SelfHostID(), target, deferExec)
		}
	}

	// Ordered policy: #1=hostA > #2=hostC > #3=hostB (intentionally non-alphabetical).
	order := []string{hostA, hostC, hostB}
	stA, err := engA.SetExecPolicy(ctx, domain.SyncExecModeOrdered, []string{" " + strings.ToUpper(hostA) + " ", hostC, hostB, hostA})
	if err != nil {
		t.Fatalf("SetExecPolicy ordered: %v", err)
	}
	if stA.ExecMode != domain.SyncExecModeOrdered || !reflect.DeepEqual(stA.ExecHostOrder, order) || stA.ActiveExecHostID != hostA || stA.PreferredExecHostID != hostA || !stA.PreferredExecHostOnline {
		t.Fatalf("unexpected status after ordered set: %+v", stA)
	}
	syncAllEngines(t, ctx, engA, engB, engC)

	// While #1 (hostA) is online: hostA executes; hostB and hostC both defer to hostA.
	if target, deferExec := engA.ShouldDeferAutoExecution(ctx, "worker:dingtalk_intake"); deferExec || target != "" {
		t.Fatalf("hostA (#1) must not defer, got target=%q defer=%v", target, deferExec)
	}
	for _, eng := range []*Engine{engB, engC} {
		if target, deferExec := eng.ShouldDeferAutoExecution(ctx, "worker:dingtalk_intake"); !deferExec || target != hostA {
			t.Fatalf("expected %s to defer to #1 (%s), got target=%q defer=%v", eng.SelfHostID(), hostA, target, deferExec)
		}
	}

	// #1 (hostA) goes offline -> #2 (hostC) seamlessly takes over (NOT #3 hostB!).
	markPeerOffline(engB, hostA, now)
	markPeerOffline(engC, hostA, now)

	if target, deferExec := engC.ShouldDeferAutoExecution(ctx, "worker:dingtalk_intake"); deferExec || target != "" {
		t.Fatalf("expected #2 (hostC) to take over when #1 offline, got target=%q defer=%v", target, deferExec)
	}
	if target, deferExec := engB.ShouldDeferAutoExecution(ctx, "worker:dingtalk_intake"); !deferExec || target != hostC {
		t.Fatalf("expected #3 (hostB) to defer to #2 (%s) when #1 offline, got target=%q defer=%v", hostC, target, deferExec)
	}
	stB := engB.Status(ctx)
	if stB.PreferredExecHostID != hostA || stB.PreferredExecHostOnline || stB.ActiveExecHostID != hostC {
		t.Fatalf("expected B status pref=%q(offline) active=%q, got pref=%q(%v) active=%q",
			hostA, hostC, stB.PreferredExecHostID, stB.PreferredExecHostOnline, stB.ActiveExecHostID)
	}

	// #2 (hostC) also goes offline -> #3 (hostB) takes over.
	markPeerOffline(engB, hostC, now)
	if target, deferExec := engB.ShouldDeferAutoExecution(ctx, "worker:dingtalk_intake"); deferExec || target != "" {
		t.Fatalf("expected #3 (hostB) to take over when #1 and #2 offline, got target=%q defer=%v", target, deferExec)
	}

	// If listed order only contains offline hostA, surviving online hosts B and C agree deterministically on canonical online[0].
	markPeerOnline(engB, hostC, now, 0)
	markPeerOnline(engC, hostB, now, 0)
	if _, err := engB.SetExecPolicy(ctx, domain.SyncExecModeOrdered, []string{hostA}); err != nil {
		t.Fatalf("SetExecPolicy [hostA]: %v", err)
	}
	// Apply policy to C directly via store ops sync.
	syncAllEngines(t, ctx, engB, engC)
	markPeerOffline(engB, hostA, now)
	markPeerOffline(engC, hostA, now)

	surviving := []string{hostB, hostC}
	sort.Slice(surviving, func(i, j int) bool { return strings.ToLower(surviving[i]) < strings.ToLower(surviving[j]) })
	wantFallback := surviving[0]
	gotB, _ := engB.SelectExecHostForWork(ctx, "worker:yunxiao_sync")
	gotC, _ := engC.SelectExecHostForWork(ctx, "worker:yunxiao_sync")
	if gotB != wantFallback || gotC != wantFallback {
		t.Fatalf("expected deterministic fallback=%q on both B and C, got B=%q C=%q", wantFallback, gotB, gotC)
	}
}

func TestWave50LegacyPreferredHostUpgradeCompatibility(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 10, 30, 0, 0, time.UTC)
	engA, engB, _, _, _ := setupWave50ThreeDesktopSpace(t, &now)
	hostA := engA.SelfHostID()

	// Write legacy-only SyncPreferredExecHostID with empty SyncExecMode on engB.
	if _, err := engB.store.UpdateSettings(ctx, func(cfg *domain.AppSettings) error {
		cfg.SyncExecMode = ""
		cfg.SyncExecHostOrder = nil
		cfg.SyncPreferredExecHostID = hostA
		return nil
	}); err != nil {
		t.Fatalf("UpdateSettings legacy: %v", err)
	}

	mode, order := engB.EffectiveExecPolicy(ctx)
	if mode != domain.SyncExecModeOrdered || !reflect.DeepEqual(order, []string{hostA}) {
		t.Fatalf("expected legacy upgrade to ordered [%s], got mode=%q order=%v", hostA, mode, order)
	}
	if target, deferExec := engB.ShouldDeferAutoExecution(ctx, "auto:nightly:1"); !deferExec || target != hostA {
		t.Fatalf("expected engB to defer to legacy preferred %q, got target=%q defer=%v", hostA, target, deferExec)
	}
}

func TestWave50RoundRobinRotationAndFailover(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 11, 0, 0, 0, time.UTC)
	engA, engB, engC, _, _ := setupWave50ThreeDesktopSpace(t, &now)
	hostA, hostB, hostC := engA.SelfHostID(), engB.SelfHostID(), engC.SelfHostID()

	ring := []string{hostC, hostA, hostB}
	if _, err := engA.SetExecPolicy(ctx, domain.SyncExecModeRoundRobin, ring); err != nil {
		t.Fatalf("SetExecPolicy round_robin: %v", err)
	}
	syncAllEngines(t, ctx, engA, engB, engC)

	// 1. Consecutive CodeReview MRs rotate literally Host 0 -> Host 1 -> Host 2 -> Host 0 with 100% agreement.
	crKeys := []string{"cr:org/repo#300", "cr:org/repo#301", "cr:org/repo#302", "cr:org/repo#303"}
	for i, key := range crKeys {
		want := ring[(300+i)%3]
		for _, eng := range []*Engine{engA, engB, engC} {
			got, deferExec := eng.SelectExecHostForWork(ctx, key)
			if got != want {
				t.Fatalf("key=%q on %s: want %q, got %q", key, eng.SelfHostID(), want, got)
			}
			wantDefer := !strings.EqualFold(eng.SelfHostID(), want)
			if deferExec != wantDefer {
				t.Fatalf("key=%q on %s: want defer=%v, got %v", key, eng.SelfHostID(), wantDefer, deferExec)
			}
		}
	}

	// 2. Patchset format ("cr:repo:307:ps1") and timestamp/epoch automation slots rotate sequentially.
	slotKeys := []string{
		"auto:daily-check:2026-12-21T12:00",
		"auto:daily-check:2026-12-21T12:01",
		"auto:daily-check:2026-12-21T12:02",
	}
	seenSlots := make(map[string]bool)
	for _, key := range slotKeys {
		tA, _ := engA.SelectExecHostForWork(ctx, key)
		tB, _ := engB.SelectExecHostForWork(ctx, key)
		tC, _ := engC.SelectExecHostForWork(ctx, key)
		if tA != tB || tB != tC {
			t.Fatalf("disagreement on %q: A=%q B=%q C=%q", key, tA, tB, tC)
		}
		seenSlots[tA] = true
	}
	if len(seenSlots) != 3 {
		t.Fatalf("expected 3 consecutive minute slots to hit all 3 hosts, got %v", seenSlots)
	}

	// Verify numeric reminders and cr:repo:num:ps1 extraction explicitly.
	if seq, ok := extractRoundRobinSequence("cr:repo:307:ps1"); !ok || seq != 307 {
		t.Fatalf("expected cr:repo:307:ps1 -> 307, got seq=%d ok=%v", seq, ok)
	}
	if seq, ok := extractRoundRobinSequence("worker:reminders:283456"); !ok || seq != 283456 {
		t.Fatalf("expected worker:reminders:283456 -> 283456, got seq=%d ok=%v", seq, ok)
	}
	if _, ok := extractRoundRobinSequence("worker:dingtalk_intake"); ok {
		t.Fatalf("expected non-numeric worker:dingtalk_intake to fall back to hash")
	}

	// 3. Non-numeric continuous streams stay stably pinned with 100% agreement across hosts.
	streamOwnerA, _ := engA.SelectExecHostForWork(ctx, "worker:dingtalk_intake")
	streamOwnerB, _ := engB.SelectExecHostForWork(ctx, "worker:dingtalk_intake")
	streamOwnerC, _ := engC.SelectExecHostForWork(ctx, "worker:dingtalk_intake")
	if streamOwnerA == "" || streamOwnerA != streamOwnerB || streamOwnerB != streamOwnerC {
		t.Fatalf("expected stable stream owner agreement, got A=%q B=%q C=%q", streamOwnerA, streamOwnerB, streamOwnerC)
	}

	// 4. Failover when ring[0] (hostC) goes offline -> remaining 2-node ring [hostA, hostB] rotates cleanly with 0 deadlock.
	markPeerOffline(engA, hostC, now)
	markPeerOffline(engB, hostC, now)
	for i := 0; i < 4; i++ {
		key := fmt.Sprintf("auto:rule:%d", 100+i)
		want := []string{hostA, hostB}[(100+i)%2]
		gA, dA := engA.SelectExecHostForWork(ctx, key)
		gB, dB := engB.SelectExecHostForWork(ctx, key)
		if gA != want || gB != want {
			t.Fatalf("failover %q: want %q, got A=%q B=%q", key, want, gA, gB)
		}
		if dA == dB {
			t.Fatalf("failover %q: expected exactly 1 winner (no deadlock/dual-run), got dA=%v dB=%v", key, dA, dB)
		}
	}
}

func TestWave50RandomAgreementUniformityAndFailover(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	engA, engB, engC, _, _ := setupWave50ThreeDesktopSpace(t, &now)
	hostA, hostB, hostC := engA.SelfHostID(), engB.SelfHostID(), engC.SelfHostID()

	if _, err := engA.SetExecPolicy(ctx, domain.SyncExecModeRandom, nil); err != nil {
		t.Fatalf("SetExecPolicy random: %v", err)
	}
	syncAllEngines(t, ctx, engA, engB, engC)

	counts := map[string]int{hostA: 0, hostB: 0, hostC: 0}
	const totalKeys = 300
	var keyOwnedByA string
	for i := 0; i < totalKeys; i++ {
		key := fmt.Sprintf("task:random-item-%04d", i)
		tA, dA := engA.SelectExecHostForWork(ctx, key)
		tB, dB := engB.SelectExecHostForWork(ctx, key)
		tC, dC := engC.SelectExecHostForWork(ctx, key)
		if tA == "" || tA != tB || tB != tC {
			t.Fatalf("random disagreement for %q: A=%q B=%q C=%q", key, tA, tB, tC)
		}
		winners := 0
		if !dA {
			winners++
		}
		if !dB {
			winners++
		}
		if !dC {
			winners++
		}
		if winners != 1 {
			t.Fatalf("expected exactly 1 winner for %q, got %d (dA=%v dB=%v dC=%v)", key, winners, dA, dB, dC)
		}
		counts[tA]++
		if tA == hostA && keyOwnedByA == "" {
			keyOwnedByA = key
		}
	}
	for hid, c := range counts {
		if c < 60 || c > 140 {
			t.Fatalf("random distribution out of expected uniform band for %s: %d/%d (all=%v)", hid, c, totalKeys, counts)
		}
	}

	// Failover: chosen hostA goes offline -> remaining B and C immediately agree on a new owner!
	markPeerOffline(engB, hostA, now)
	markPeerOffline(engC, hostA, now)
	newB, dB := engB.SelectExecHostForWork(ctx, keyOwnedByA)
	newC, dC := engC.SelectExecHostForWork(ctx, keyOwnedByA)
	if newB == "" || newB == hostA || newB != newC || dB == dC {
		t.Fatalf("expected B and C to agree on surviving owner for %q, got B=%q(defer=%v) C=%q(defer=%v)", keyOwnedByA, newB, dB, newC, dC)
	}
}

func TestWave50LeastBusyLoadAndTieBreaking(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)
	engA, engB, engC, _, _ := setupWave50ThreeDesktopSpace(t, &now)
	hostA, hostB, hostC := engA.SelfHostID(), engB.SelfHostID(), engC.SelfHostID()

	// Set least_busy with tie-break order [hostC, hostA, hostB].
	if _, err := engA.SetExecPolicy(ctx, domain.SyncExecModeLeastBusy, []string{hostC, hostA, hostB}); err != nil {
		t.Fatalf("SetExecPolicy least_busy: %v", err)
	}
	syncAllEngines(t, ctx, engA, engB, engC)

	// 1. All hosts idle (0 runs): tie broken by SyncExecHostOrder -> hostC wins on all 3 hosts.
	for _, eng := range []*Engine{engA, engB, engC} {
		target, _ := eng.SelectExecHostForWork(ctx, "task:idle-tie")
		if target != hostC {
			t.Fatalf("expected tie-break winner %q on %s, got %q", hostC, eng.SelfHostID(), target)
		}
		if st := eng.Status(ctx); st.ActiveExecHostID != hostC {
			t.Fatalf("expected Status.ActiveExecHostID=%q on %s, got %q", hostC, eng.SelfHostID(), st.ActiveExecHostID)
		}
	}

	// 2. Load hostA=2 runs, hostC=1 run, hostB=0 runs -> hostB (least busy) wins on ALL 3 hosts!
	for i := 0; i < 2; i++ {
		if err := engA.PublishTaskRun(ctx, domain.TaskRunProjection{
			RunID:       fmt.Sprintf("run-a-%d", i),
			SyncKey: fmt.Sprintf("task-a-%d", i),
			Status:      domain.StatusRunning,
			HeartbeatAt: now,
		}); err != nil {
			t.Fatalf("engA.PublishTaskRun: %v", err)
		}
	}
	if err := engC.PublishTaskRun(ctx, domain.TaskRunProjection{
		RunID:       "run-c-0",
		SyncKey: "task-c-0",
		Status:      domain.StatusRunning,
		HeartbeatAt: now,
	}); err != nil {
		t.Fatalf("engC.PublishTaskRun: %v", err)
	}
	// Publish updated ActiveRuns profiles and sync to all peers.
	if err := engA.publishProfileThrottled(ctx, true); err != nil {
		t.Fatalf("engA.publishProfileThrottled: %v", err)
	}
	if err := engC.publishProfileThrottled(ctx, true); err != nil {
		t.Fatalf("engC.publishProfileThrottled: %v", err)
	}
	syncAllEngines(t, ctx, engA, engB, engC)

	for _, eng := range []*Engine{engA, engB, engC} {
		target, deferExec := eng.SelectExecHostForWork(ctx, "cr:repo#99")
		if target != hostB {
			t.Fatalf("expected least-busy hostB (%q) on %s, got %q", hostB, eng.SelfHostID(), target)
		}
		wantDefer := !strings.EqualFold(eng.SelfHostID(), hostB)
		if deferExec != wantDefer {
			t.Fatalf("on %s: want defer=%v, got %v", eng.SelfHostID(), wantDefer, deferExec)
		}
		if st := eng.Status(ctx); st.ActiveExecHostID != hostB {
			t.Fatalf("expected Status.ActiveExecHostID=%q on %s, got %q", hostB, eng.SelfHostID(), st.ActiveExecHostID)
		}
	}

	// 3. Unlisted tie-breaking (empty order, equal ActiveRuns): deterministic hash guarantees 1 winner across all 3 hosts.
	if _, err := engA.SetExecPolicy(ctx, domain.SyncExecModeLeastBusy, nil); err != nil {
		t.Fatalf("SetExecPolicy least_busy empty order: %v", err)
	}
	// Reset peer ActiveRuns to equal (1) and give engB 1 run too so all three have ActiveRuns=1.
	if err := engB.PublishTaskRun(ctx, domain.TaskRunProjection{
		RunID:       "run-b-0",
		SyncKey: "task-b-0",
		Status:      domain.StatusRunning,
		HeartbeatAt: now,
	}); err != nil {
		t.Fatalf("engB.PublishTaskRun: %v", err)
	}
	if err := engA.PublishTaskRun(ctx, domain.TaskRunProjection{
		RunID:       "run-a-1",
		SyncKey: "task-a-1",
		Status:      domain.StatusDone,
		HeartbeatAt: now,
	}); err != nil {
		t.Fatalf("engA.PublishTaskRun finish: %v", err)
	}
	if err := engA.publishProfileThrottled(ctx, true); err != nil {
		t.Fatalf("engA publishProfileThrottled: %v", err)
	}
	if err := engB.publishProfileThrottled(ctx, true); err != nil {
		t.Fatalf("engB publishProfileThrottled: %v", err)
	}
	syncAllEngines(t, ctx, engA, engB, engC)

	for i := 0; i < 30; i++ {
		key := fmt.Sprintf("task:tie-unlisted-%d", i)
		tA, dA := engA.SelectExecHostForWork(ctx, key)
		tB, dB := engB.SelectExecHostForWork(ctx, key)
		tC, dC := engC.SelectExecHostForWork(ctx, key)
		if tA == "" || tA != tB || tB != tC {
			t.Fatalf("unlisted tie disagreement on %q: A=%q B=%q C=%q", key, tA, tB, tC)
		}
		winners := 0
		if !dA {
			winners++
		}
		if !dB {
			winners++
		}
		if !dC {
			winners++
		}
		if winners != 1 {
			t.Fatalf("unlisted tie %q expected exactly 1 winner, got %d", key, winners)
		}
	}
}

func TestWave50RevokeMemberOrderCleanup(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 14, 0, 0, 0, time.UTC)
	engA, engB, engC, _, _ := setupWave50ThreeDesktopSpace(t, &now)
	hostB, hostC := engB.SelfHostID(), engC.SelfHostID()

	// Ordered with [hostB, hostC]: revoking hostB leaves ordered [hostC] with preferred=hostC.
	if _, err := engA.SetExecPolicy(ctx, domain.SyncExecModeOrdered, []string{hostB, hostC}); err != nil {
		t.Fatalf("SetExecPolicy [hostB hostC]: %v", err)
	}
	stAfterB, err := engA.RevokeMember(ctx, hostB)
	if err != nil {
		t.Fatalf("RevokeMember hostB: %v", err)
	}
	if stAfterB.ExecMode != domain.SyncExecModeOrdered ||
		!reflect.DeepEqual(stAfterB.ExecHostOrder, []string{hostC}) ||
		stAfterB.PreferredExecHostID != hostC {
		t.Fatalf("expected ordered [hostC] after revoking hostB, got mode=%q order=%v pref=%q",
			stAfterB.ExecMode, stAfterB.ExecHostOrder, stAfterB.PreferredExecHostID)
	}

	// Revoking last listed host (hostC) in ordered mode resets mode back to auto!
	stAfterC, err := engA.RevokeMember(ctx, hostC)
	if err != nil {
		t.Fatalf("RevokeMember hostC: %v", err)
	}
	if stAfterC.ExecMode != domain.SyncExecModeAuto || len(stAfterC.ExecHostOrder) != 0 || stAfterC.PreferredExecHostID != "" {
		t.Fatalf("expected auto with empty order after revoking last ordered host, got mode=%q order=%v pref=%q",
			stAfterC.ExecMode, stAfterC.ExecHostOrder, stAfterC.PreferredExecHostID)
	}
}

func TestWave50LeasesRoutingAndWorkerHandback(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 15, 0, 0, 0, time.UTC)
	engA, engB, engC, mb, _ := setupWave50ThreeDesktopSpace(t, &now)
	hostA, hostB, hostC := engA.SelfHostID(), engB.SelfHostID(), engC.SelfHostID()

	// engA starts in auto mode holding two worker leases + in-flight task:* and cr:* leases.
	wTok0, ok, err := engA.AcquireLease(ctx, "worker:reminders:0", "run-w0", 2*time.Minute)
	if err != nil || !ok || wTok0 == nil {
		t.Fatalf("AcquireLease worker:reminders:0: %v %v %v", wTok0, ok, err)
	}
	wTok1, ok, err := engA.AcquireLease(ctx, "worker:reminders:1", "run-w1", 2*time.Minute)
	if err != nil || !ok || wTok1 == nil {
		t.Fatalf("AcquireLease worker:reminders:1: %v %v %v", wTok1, ok, err)
	}
	taskTok, ok, err := engA.AcquireLease(ctx, "task:in-flight-50", "run-t50", 2*time.Minute)
	if err != nil || !ok || taskTok == nil {
		t.Fatalf("AcquireLease task: %v %v %v", taskTok, ok, err)
	}
	crTok, ok, err := engA.AcquireLease(ctx, "cr:repo#50", "run-c50", 2*time.Minute)
	if err != nil || !ok || crTok == nil {
		t.Fatalf("AcquireLease cr: %v %v %v", crTok, ok, err)
	}

	// Switch to round_robin [hostA, hostB, hostC]:
	// - worker:reminders:0 -> seq 0 % 3 = 0 -> hostA (KEEP held!)
	// - worker:reminders:1 -> seq 1 % 3 = 1 -> hostB (RELEASED asynchronously!)
	// - task:* & cr:* -> NEVER touched!
	if _, err := engA.SetExecPolicy(ctx, domain.SyncExecModeRoundRobin, []string{hostA, hostB, hostC}); err != nil {
		t.Fatalf("SetExecPolicy round_robin: %v", err)
	}
	if !engA.IsLeaseHeldBySelf("worker:reminders:0") {
		t.Fatalf("expected worker:reminders:0 owned by hostA to stay held")
	}
	if engA.IsLeaseHeldBySelf("worker:reminders:1") {
		t.Fatalf("expected worker:reminders:1 deferred to hostB to be released")
	}
	if !engA.IsLeaseHeldBySelf("task:in-flight-50") || !engA.IsLeaseHeldBySelf("cr:repo#50") {
		t.Fatalf("expected in-flight task:* and cr:* leases to stay held")
	}

	syncAllEngines(t, ctx, engA, engB, engC)

	// Wait briefly for async release goroutine, then confirm engB claims worker:reminders:1.
	deadline := time.Now().Add(2 * time.Second)
	for {
		tok, ok, err := engB.AcquireLease(ctx, "worker:reminders:1", "run-b-w1", 2*time.Minute)
		if err == nil && ok && tok != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected engB to claim released worker:reminders:1, last err=%v", err)
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Deferred auto:* lease on engC (auto:rule:0 -> hostA) uses 0 mailbox HTTP calls.
	mb.resetCounters()
	tok, ok, err := engC.AcquireLease(ctx, "auto:rule:0", "run-c-auto0", 2*time.Minute)
	var prefErr *LeasePreferredHostError
	if ok || tok != nil || !errors.As(err, &prefErr) || prefErr.PreferredHostID != hostA {
		t.Fatalf("expected engC auto:rule:0 deferred to %q, got tok=%v ok=%v err=%v", hostA, tok, ok, err)
	}
	if mb.gets.Load() != 0 || mb.puts.Load() != 0 || mb.deletes.Load() != 0 {
		t.Fatalf("expected 0 mailbox requests on deferred AcquireLease, got gets=%d puts=%d deletes=%d",
			mb.gets.Load(), mb.puts.Load(), mb.deletes.Load())
	}

	// Switch policy on engA to ordered [hostB]: RenewLease on worker:reminders:0 yields to hostB,
	// while RenewLease on task:* and cr:* remains unaffected!
	if _, _, err := engA.store.SetSyncExecPolicy(ctx, domain.SyncExecModeOrdered, []string{hostB}); err != nil {
		t.Fatalf("store.SetSyncExecPolicy: %v", err)
	}
	rErr := engA.RenewLease(ctx, wTok0, 2*time.Minute)
	prefErr = nil
	if !errors.As(rErr, &prefErr) || prefErr.PreferredHostID != hostB {
		t.Fatalf("expected RenewLease(worker:reminders:0) LeasePreferredHostError(%q), got %v", hostB, rErr)
	}
	if engA.IsLeaseHeldBySelf("worker:reminders:0") {
		t.Fatalf("expected worker:reminders:0 removed from heldLeases after RenewLease handback")
	}
	if err := engA.RenewLease(ctx, taskTok, 2*time.Minute); err != nil {
		t.Fatalf("expected RenewLease(task:*) unaffected, got %v", err)
	}
	if err := engA.RenewLease(ctx, crTok, 2*time.Minute); err != nil {
		t.Fatalf("expected RenewLease(cr:*) unaffected, got %v", err)
	}
}
