package store

import (
	"context"
	"encoding/json"
	"testing"

	"starhelm/internal/domain"
)

func TestWave48SetSyncPreferredExecHostPersistenceAndClear(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	got, err := st.SetSyncPreferredExecHost(ctx, "  host-desktop-1 \t\n ")
	if err != nil {
		t.Fatalf("SetSyncPreferredExecHost set: %v", err)
	}
	if got != "host-desktop-1" {
		t.Fatalf("expected trimmed host-desktop-1, got %q", got)
	}

	loaded, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if loaded.SyncPreferredExecHostID != "host-desktop-1" {
		t.Fatalf("expected persisted SyncPreferredExecHostID=host-desktop-1, got %q", loaded.SyncPreferredExecHostID)
	}

	// Re-open DB from disk to confirm persistence beyond settings cache.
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
	if reloaded.SyncPreferredExecHostID != "host-desktop-1" {
		t.Fatalf("expected reloaded SyncPreferredExecHostID=host-desktop-1, got %q", reloaded.SyncPreferredExecHostID)
	}

	// Clear via whitespace-only string.
	cleared, err := st2.SetSyncPreferredExecHost(ctx, "   \t\r\n ")
	if err != nil {
		t.Fatalf("SetSyncPreferredExecHost clear whitespace: %v", err)
	}
	if cleared != "" {
		t.Fatalf("expected empty string after clear, got %q", cleared)
	}
	finalCfg, err := st2.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings final: %v", err)
	}
	if finalCfg.SyncPreferredExecHostID != "" {
		t.Fatalf("expected empty SyncPreferredExecHostID after clear, got %q", finalCfg.SyncPreferredExecHostID)
	}
}

func TestWave48PreferredExecHostCRDTSyncAndLWW(t *testing.T) {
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

	stA.SetSyncRecorder("host-a", makeTestHLCClock("host-a", 1700000001000))
	stB.SetSyncRecorder("host-b", makeTestHLCClock("host-b", 1700000002000))

	// Warm settings cache on both stores to verify remote application invalidates cache.
	if _, err := stA.LoadSettings(ctx); err != nil {
		t.Fatalf("warm A: %v", err)
	}
	if _, err := stB.LoadSettings(ctx); err != nil {
		t.Fatalf("warm B: %v", err)
	}

	if _, err := stA.SetSyncPreferredExecHost(ctx, "host-a"); err != nil {
		t.Fatalf("A SetSyncPreferredExecHost: %v", err)
	}
	opsA, err := stA.ListPendingSyncOps(ctx, 200)
	if err != nil {
		t.Fatalf("ListPendingSyncOps A: %v", err)
	}

	var prefOpA domain.SyncOp
	for _, op := range opsA {
		if op.EntityType == "setting" && op.EntityKey == "app_settings" && op.Field == syncPreferredExecHostField {
			prefOpA = op
		}
	}
	if prefOpA.OpID == "" {
		t.Fatalf("expected emitted sync_preferred_exec_host_id op in %+v", opsA)
	}
	if !isKnownSyncOpSchema(prefOpA.EntityType, prefOpA.EntityKey, prefOpA.Field) {
		t.Fatalf("expected isKnownSyncOpSchema=true for %s", prefOpA.Field)
	}
	var decoded string
	if err := json.Unmarshal([]byte(prefOpA.ValueJSON), &decoded); err != nil || decoded != "host-a" {
		t.Fatalf("unexpected ValueJSON: %s (err=%v)", prefOpA.ValueJSON, err)
	}

	// Replicate A -> B via batch apply and verify cache invalidation & MutationSeq bump.
	seqBBefore := stB.MutationSeq()
	sumB, err := stB.ApplyRemoteSyncOpsBatchDetailed(ctx, opsA)
	if err != nil {
		t.Fatalf("B ApplyRemoteSyncOpsBatchDetailed: %v", err)
	}
	if !sumB.SettingsChanged || stB.MutationSeq() <= seqBBefore {
		t.Fatalf("expected SettingsChanged=true and MutationSeq bump (before=%d after=%d sum=%+v)", seqBBefore, stB.MutationSeq(), sumB)
	}
	cfgB, err := stB.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings B: %v", err)
	}
	if cfgB.SyncPreferredExecHostID != "host-a" {
		t.Fatalf("expected B SyncPreferredExecHostID=host-a, got %q", cfgB.SyncPreferredExecHostID)
	}

	// Store B clears preferred host with a strictly newer HLC and replicates to A.
	stB.SetSyncRecorder("host-b", makeTestHLCClock("host-b", 1700000099000))
	if _, err := stB.SetSyncPreferredExecHost(ctx, ""); err != nil {
		t.Fatalf("B clear preferred host: %v", err)
	}
	opsB, err := stB.ListPendingSyncOps(ctx, 50)
	if err != nil {
		t.Fatalf("ListPendingSyncOps B: %v", err)
	}
	var clearOp domain.SyncOp
	for _, op := range opsB {
		if op.Field == syncPreferredExecHostField {
			clearOp = op
		}
	}
	if clearOp.OpID == "" || clearOp.ValueJSON != `""` {
		t.Fatalf("expected clear op with empty JSON string, got %+v", clearOp)
	}

	applied, err := stA.ApplyRemoteSyncOp(ctx, clearOp)
	if err != nil || !applied {
		t.Fatalf("A apply clearOp: applied=%v err=%v", applied, err)
	}
	cfgA, err := stA.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings A after clear: %v", err)
	}
	if cfgA.SyncPreferredExecHostID != "" {
		t.Fatalf("expected A SyncPreferredExecHostID cleared, got %q", cfgA.SyncPreferredExecHostID)
	}

	// Replaying stale older set op must be rejected by LWW field clock.
	staleApplied, err := stA.ApplyRemoteSyncOp(ctx, prefOpA)
	if err != nil {
		t.Fatalf("stale ApplyRemoteSyncOp err: %v", err)
	}
	if staleApplied {
		t.Fatalf("expected stale preferred host op to be rejected by LWW clock")
	}
}

func TestWave48PreferredExecHostExportBaselineOps(t *testing.T) {
	ctx := context.Background()
	stA, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	defer stA.Close()
	stA.SetSyncRecorder("host-a", makeTestHLCClock("host-a", 1700000005000))

	if _, err := stA.SetSyncPreferredExecHost(ctx, "host-workstation"); err != nil {
		t.Fatalf("SetSyncPreferredExecHost: %v", err)
	}

	baseline, err := stA.ExportBaselineOps(ctx, "host-a", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps: %v", err)
	}
	var found bool
	for _, op := range baseline {
		if op.EntityType == "setting" && op.EntityKey == "app_settings" && op.Field == syncPreferredExecHostField {
			found = true
			if op.ValueJSON != `"host-workstation"` {
				t.Fatalf("unexpected baseline ValueJSON: %s", op.ValueJSON)
			}
		}
	}
	if !found {
		t.Fatalf("expected sync_preferred_exec_host_id in baseline ops")
	}

	// Applying baseline to a fresh store C must restore SyncPreferredExecHostID.
	stC, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open C: %v", err)
	}
	defer stC.Close()
	if _, err := stC.ApplyRemoteSyncOpsBatchDetailed(ctx, baseline); err != nil {
		t.Fatalf("C ApplyRemoteSyncOpsBatchDetailed: %v", err)
	}
	cfgC, err := stC.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings C: %v", err)
	}
	if cfgC.SyncPreferredExecHostID != "host-workstation" {
		t.Fatalf("expected C SyncPreferredExecHostID=host-workstation, got %q", cfgC.SyncPreferredExecHostID)
	}

	// When cleared, baseline export must NOT emit sync_preferred_exec_host_id.
	if _, err := stA.SetSyncPreferredExecHost(ctx, ""); err != nil {
		t.Fatalf("clear preferred host: %v", err)
	}
	baselineAfterClear, err := stA.ExportBaselineOps(ctx, "host-a", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps after clear: %v", err)
	}
	for _, op := range baselineAfterClear {
		if op.Field == syncPreferredExecHostField {
			t.Fatalf("did not expect sync_preferred_exec_host_id in baseline when empty, got %+v", op)
		}
	}
}
