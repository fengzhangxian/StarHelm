package store

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"starhelm/internal/domain"
)

func TestWave50SetSyncExecPolicyPersistenceAndCompat(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	mode, order, err := st.SetSyncExecPolicy(ctx, "  ORDERED ", []string{"  host-a ", "", "host-b", "HOST-A", "host-c  "})
	if err != nil {
		t.Fatalf("SetSyncExecPolicy ordered: %v", err)
	}
	if mode != domain.SyncExecModeOrdered {
		t.Fatalf("expected mode=%q, got %q", domain.SyncExecModeOrdered, mode)
	}
	wantOrder := []string{"host-a", "host-b", "host-c"}
	if !reflect.DeepEqual(order, wantOrder) {
		t.Fatalf("expected order=%v, got %v", wantOrder, order)
	}

	loaded, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if loaded.SyncExecMode != domain.SyncExecModeOrdered || !reflect.DeepEqual(loaded.SyncExecHostOrder, wantOrder) {
		t.Fatalf("unexpected persisted policy: mode=%q order=%v", loaded.SyncExecMode, loaded.SyncExecHostOrder)
	}
	if loaded.SyncPreferredExecHostID != "host-a" {
		t.Fatalf("expected backwards-compat SyncPreferredExecHostID=host-a, got %q", loaded.SyncPreferredExecHostID)
	}

	// Re-open DB from disk to confirm persistence beyond in-memory cache.
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	st2, err := Open(dir)
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer st2.Close()

	reloaded, err := st2.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings after reopen: %v", err)
	}
	if reloaded.SyncExecMode != domain.SyncExecModeOrdered ||
		!reflect.DeepEqual(reloaded.SyncExecHostOrder, wantOrder) ||
		reloaded.SyncPreferredExecHostID != "host-a" {
		t.Fatalf("unexpected reloaded settings: mode=%q order=%v pref=%q",
			reloaded.SyncExecMode, reloaded.SyncExecHostOrder, reloaded.SyncPreferredExecHostID)
	}

	// Switching to round_robin clears SyncPreferredExecHostID while keeping host order.
	modeRR, orderRR, err := st2.SetSyncExecPolicy(ctx, domain.SyncExecModeRoundRobin, []string{"host-b", "host-c"})
	if err != nil {
		t.Fatalf("SetSyncExecPolicy round_robin: %v", err)
	}
	if modeRR != domain.SyncExecModeRoundRobin || !reflect.DeepEqual(orderRR, []string{"host-b", "host-c"}) {
		t.Fatalf("unexpected round_robin result: mode=%q order=%v", modeRR, orderRR)
	}
	cfgRR, err := st2.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings round_robin: %v", err)
	}
	if cfgRR.SyncPreferredExecHostID != "" {
		t.Fatalf("expected SyncPreferredExecHostID cleared in non-ordered mode, got %q", cfgRR.SyncPreferredExecHostID)
	}

	// Legacy SetSyncPreferredExecHost aligns mode="ordered" and moves host to front preserving remaining order.
	pref, err := st2.SetSyncPreferredExecHost(ctx, "host-c")
	if err != nil {
		t.Fatalf("SetSyncPreferredExecHost host-c: %v", err)
	}
	if pref != "host-c" {
		t.Fatalf("expected pref=host-c, got %q", pref)
	}
	cfgPref, err := st2.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings after SetSyncPreferredExecHost: %v", err)
	}
	if cfgPref.SyncExecMode != domain.SyncExecModeOrdered ||
		!reflect.DeepEqual(cfgPref.SyncExecHostOrder, []string{"host-c", "host-b"}) ||
		cfgPref.SyncPreferredExecHostID != "host-c" {
		t.Fatalf("unexpected aligned settings: mode=%q order=%v pref=%q",
			cfgPref.SyncExecMode, cfgPref.SyncExecHostOrder, cfgPref.SyncPreferredExecHostID)
	}

	// Clearing via SetSyncPreferredExecHost("") switches back to auto and clears SyncPreferredExecHostID.
	if cleared, err := st2.SetSyncPreferredExecHost(ctx, ""); err != nil || cleared != "" {
		t.Fatalf("SetSyncPreferredExecHost clear: cleared=%q err=%v", cleared, err)
	}
	cfgAuto, err := st2.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings auto: %v", err)
	}
	if cfgAuto.SyncExecMode != domain.SyncExecModeAuto || cfgAuto.SyncPreferredExecHostID != "" {
		t.Fatalf("expected mode=auto and empty pref, got mode=%q pref=%q", cfgAuto.SyncExecMode, cfgAuto.SyncPreferredExecHostID)
	}
}

func TestWave50ExecPolicyCRDTSyncLWWAndBaseline(t *testing.T) {
	ctx := context.Background()
	stA, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	defer stA.Close()
	stB, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open B: %v", err)
	}
	defer stB.Close()

	stA.SetSyncRecorder("host-a", makeTestHLCClock("host-a", 1700100001000))
	stB.SetSyncRecorder("host-b", makeTestHLCClock("host-b", 1700100002000))

	// Warm settings cache on both stores to verify remote apply invalidates cache.
	if _, err := stA.LoadSettings(ctx); err != nil {
		t.Fatalf("warm A: %v", err)
	}
	if _, err := stB.LoadSettings(ctx); err != nil {
		t.Fatalf("warm B: %v", err)
	}

	if _, _, err := stA.SetSyncExecPolicy(ctx, domain.SyncExecModeOrdered, []string{"host-a", "host-b"}); err != nil {
		t.Fatalf("A SetSyncExecPolicy: %v", err)
	}
	opsA, err := stA.ListPendingSyncOps(ctx, 200)
	if err != nil {
		t.Fatalf("ListPendingSyncOps A: %v", err)
	}

	var modeOpA, orderOpA, prefOpA domain.SyncOp
	for _, op := range opsA {
		if op.EntityType == "setting" && op.EntityKey == "app_settings" {
			switch op.Field {
			case syncExecModeField:
				modeOpA = op
			case syncExecHostOrderField:
				orderOpA = op
			case syncPreferredExecHostField:
				prefOpA = op
			}
		}
	}
	if modeOpA.OpID == "" || orderOpA.OpID == "" || prefOpA.OpID == "" {
		t.Fatalf("expected all 3 exec policy ops emitted, got mode=%q order=%q pref=%q", modeOpA.OpID, orderOpA.OpID, prefOpA.OpID)
	}
	for _, op := range []domain.SyncOp{modeOpA, orderOpA, prefOpA} {
		if !isKnownSyncOpSchema(op.EntityType, op.EntityKey, op.Field) {
			t.Fatalf("expected isKnownSyncOpSchema=true for %s", op.Field)
		}
	}
	var decodedOrder []string
	if err := json.Unmarshal([]byte(orderOpA.ValueJSON), &decodedOrder); err != nil || !reflect.DeepEqual(decodedOrder, []string{"host-a", "host-b"}) {
		t.Fatalf("unexpected order ValueJSON: %s (err=%v)", orderOpA.ValueJSON, err)
	}

	// Replicate A -> B and verify cache invalidation & MutationSeq bump.
	seqBefore := stB.MutationSeq()
	sumB, err := stB.ApplyRemoteSyncOpsBatchDetailed(ctx, opsA)
	if err != nil {
		t.Fatalf("B ApplyRemoteSyncOpsBatchDetailed: %v", err)
	}
	if !sumB.SettingsChanged || stB.MutationSeq() <= seqBefore {
		t.Fatalf("expected SettingsChanged=true and MutationSeq bump (before=%d after=%d sum=%+v)", seqBefore, stB.MutationSeq(), sumB)
	}
	cfgB, err := stB.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings B: %v", err)
	}
	if cfgB.SyncExecMode != domain.SyncExecModeOrdered ||
		!reflect.DeepEqual(cfgB.SyncExecHostOrder, []string{"host-a", "host-b"}) ||
		cfgB.SyncPreferredExecHostID != "host-a" {
		t.Fatalf("unexpected replicated B policy: mode=%q order=%v pref=%q",
			cfgB.SyncExecMode, cfgB.SyncExecHostOrder, cfgB.SyncPreferredExecHostID)
	}

	// Store B switches to least_busy with empty order at newer HLC and replicates to A.
	stB.SetSyncRecorder("host-b", makeTestHLCClock("host-b", 1700100099000))
	if _, _, err := stB.SetSyncExecPolicy(ctx, domain.SyncExecModeLeastBusy, nil); err != nil {
		t.Fatalf("B SetSyncExecPolicy least_busy: %v", err)
	}
	opsB, err := stB.ListPendingSyncOps(ctx, 200)
	if err != nil {
		t.Fatalf("ListPendingSyncOps B: %v", err)
	}
	if _, err := stA.ApplyRemoteSyncOpsBatchDetailed(ctx, opsB); err != nil {
		t.Fatalf("A apply opsB: %v", err)
	}
	cfgA, err := stA.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings A after B update: %v", err)
	}
	if cfgA.SyncExecMode != domain.SyncExecModeLeastBusy || len(cfgA.SyncExecHostOrder) != 0 || cfgA.SyncPreferredExecHostID != "" {
		t.Fatalf("expected A updated to least_busy with empty order/pref, got mode=%q order=%v pref=%q",
			cfgA.SyncExecMode, cfgA.SyncExecHostOrder, cfgA.SyncPreferredExecHostID)
	}

	// Replaying stale older mode/order ops from A must be rejected by LWW field clock.
	if applied, err := stA.ApplyRemoteSyncOp(ctx, modeOpA); err != nil || applied {
		t.Fatalf("expected stale mode op rejected by LWW, applied=%v err=%v", applied, err)
	}
	if applied, err := stA.ApplyRemoteSyncOp(ctx, orderOpA); err != nil || applied {
		t.Fatalf("expected stale order op rejected by LWW, applied=%v err=%v", applied, err)
	}

	// ExportBaselineOps must preserve mode and order onto a brand-new store C.
	stA.SetSyncRecorder("host-a", makeTestHLCClock("host-a", 1700100200000))
	if _, _, err := stA.SetSyncExecPolicy(ctx, domain.SyncExecModeRoundRobin, []string{"host-b", "host-a"}); err != nil {
		t.Fatalf("A SetSyncExecPolicy round_robin: %v", err)
	}
	baseline, err := stA.ExportBaselineOps(ctx, "host-a", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps: %v", err)
	}
	var foundMode, foundOrder bool
	for _, op := range baseline {
		if op.EntityType == "setting" && op.EntityKey == "app_settings" {
			if op.Field == syncExecModeField && op.ValueJSON == `"round_robin"` {
				foundMode = true
			}
			if op.Field == syncExecHostOrderField && op.ValueJSON == `["host-b","host-a"]` {
				foundOrder = true
			}
		}
	}
	if !foundMode || !foundOrder {
		t.Fatalf("expected baseline ops for sync_exec_mode and sync_exec_host_order, foundMode=%v foundOrder=%v", foundMode, foundOrder)
	}

	stC, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open C: %v", err)
	}
	defer stC.Close()
	if _, err := stC.ApplyRemoteSyncOpsBatchDetailed(ctx, baseline); err != nil {
		t.Fatalf("C apply baseline: %v", err)
	}
	cfgC, err := stC.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings C: %v", err)
	}
	if cfgC.SyncExecMode != domain.SyncExecModeRoundRobin || !reflect.DeepEqual(cfgC.SyncExecHostOrder, []string{"host-b", "host-a"}) {
		t.Fatalf("expected C restored round_robin [host-b host-a], got mode=%q order=%v", cfgC.SyncExecMode, cfgC.SyncExecHostOrder)
	}
}

func TestWave50LegacyPreferredExecHostOnlyPreservesEmptyExecMode(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Simulate receiving only a legacy Wave-48 sync_preferred_exec_host_id op (no sync_exec_mode op).
	legacyOp := domain.SyncOp{
		OpID:       "legacy-op-1",
		HLC:        makeTestHLCClock("host-old", 1700200001000)(),
		HostID:     "host-old",
		EntityType: "setting",
		EntityKey:  "app_settings",
		Field:      syncPreferredExecHostField,
		OpKind:     "set",
		ValueJSON:  `"host-legacy-primary"`,
	}
	applied, err := st.ApplyRemoteSyncOp(ctx, legacyOp)
	if err != nil || !applied {
		t.Fatalf("ApplyRemoteSyncOp legacy: applied=%v err=%v", applied, err)
	}
	cfg, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if cfg.SyncPreferredExecHostID != "host-legacy-primary" {
		t.Fatalf("expected SyncPreferredExecHostID=host-legacy-primary, got %q", cfg.SyncPreferredExecHostID)
	}
	if cfg.SyncExecMode != "" {
		t.Fatalf("expected SyncExecMode empty for legacy upgrade compatibility, got %q", cfg.SyncExecMode)
	}
}
