package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"starhelm/internal/domain"
)

func TestSetSyncMemberAliasValidationAndSanitization(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Empty hostID must error.
	if _, err := st.SetSyncMemberAlias(ctx, "   ", "Office PC"); err == nil {
		t.Fatal("expected error for empty hostID")
	}

	// Collapses newlines/tabs/extra spaces and trims edges.
	got, err := st.SetSyncMemberAlias(ctx, " host-1 ", "  办公\t主力\r\n  台式机  ")
	if err != nil {
		t.Fatalf("SetSyncMemberAlias whitespace: %v", err)
	}
	if got["host-1"] != "办公 主力 台式机" {
		t.Fatalf("expected collapsed alias, got %q", got["host-1"])
	}

	// Returned map must be isolated from internal settings cache.
	got["host-1"] = "mutated-outside"
	loaded, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings: %v", err)
	}
	if loaded.SyncMemberAliases["host-1"] != "办公 主力 台式机" {
		t.Fatalf("returned map mutated cached settings: %+v", loaded.SyncMemberAliases)
	}
	loaded.SyncMemberAliases["host-1"] = "mutated-loaded"
	loaded2, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings #2: %v", err)
	}
	if loaded2.SyncMemberAliases["host-1"] != "办公 主力 台式机" {
		t.Fatalf("LoadSettings map mutated cached settings: %+v", loaded2.SyncMemberAliases)
	}

	// UTF-8 32-rune cap with multibyte Chinese + emoji without splitting code points.
	longUTF8 := "一二三四五六七八九十甲乙丙丁戊己庚辛壬癸子丑寅卯辰巳午未申酉戌亥🚀🌟✨"
	got, err = st.SetSyncMemberAlias(ctx, "host-utf8", longUTF8)
	if err != nil {
		t.Fatalf("SetSyncMemberAlias utf8 cap: %v", err)
	}
	capped := got["host-utf8"]
	if !utf8.ValidString(capped) {
		t.Fatalf("capped alias is invalid UTF-8: %q", capped)
	}
	if rc := utf8.RuneCountInString(capped); rc != 32 {
		t.Fatalf("expected exactly 32 runes, got %d (%q)", rc, capped)
	}

	// Case-insensitive cleanup: setting "HOST-1" replaces "host-1" under canonical key "HOST-1".
	got, err = st.SetSyncMemberAlias(ctx, "HOST-1", "公司主机")
	if err != nil {
		t.Fatalf("SetSyncMemberAlias case cleanup: %v", err)
	}
	if _, oldExists := got["host-1"]; oldExists {
		t.Fatalf("expected old casing key host-1 to be cleaned up, got %+v", got)
	}
	if got["HOST-1"] != "公司主机" {
		t.Fatalf("expected HOST-1=公司主机, got %+v", got)
	}

	// Clearing via empty / whitespace-only removes the key cleanly.
	got, err = st.SetSyncMemberAlias(ctx, "host-1", "  \t\n  ")
	if err != nil {
		t.Fatalf("SetSyncMemberAlias clear: %v", err)
	}
	if _, exists := got["HOST-1"]; exists {
		t.Fatalf("expected HOST-1 to be removed, got %+v", got)
	}
	if got["host-utf8"] != capped {
		t.Fatalf("expected host-utf8 preserved, got %+v", got)
	}

	// Clearing last remaining alias leaves SyncMemberAliases empty/nil.
	got, err = st.SetSyncMemberAlias(ctx, "host-utf8", "")
	if err != nil {
		t.Fatalf("SetSyncMemberAlias clear last: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("expected empty alias map after clearing all, got %+v", got)
	}
	finalCfg, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings final: %v", err)
	}
	if len(finalCfg.SyncMemberAliases) != 0 {
		t.Fatalf("expected persisted SyncMemberAliases empty, got %+v", finalCfg.SyncMemberAliases)
	}
}

func TestSyncMemberAliasCRDTConcurrentRenameAndClear(t *testing.T) {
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
	stB.SetSyncRecorder("host-b", makeTestHLCClock("host-b", 1700000001000))

	// Warm settings cache on both stores to verify remote application invalidates settingsCache.
	if _, err := stA.LoadSettings(ctx); err != nil {
		t.Fatalf("warm A: %v", err)
	}
	if _, err := stB.LoadSettings(ctx); err != nil {
		t.Fatalf("warm B: %v", err)
	}

	// Concurrent independent renames: PC A renames Host 1, PC B renames Host 2.
	if _, err := stA.SetSyncMemberAlias(ctx, "host-1", "办公室主力机"); err != nil {
		t.Fatalf("A rename host-1: %v", err)
	}
	if _, err := stB.SetSyncMemberAlias(ctx, "host-2", "家里 MacBook"); err != nil {
		t.Fatalf("B rename host-2: %v", err)
	}

	opsA, err := stA.ListPendingSyncOps(ctx, 200)
	if err != nil {
		t.Fatalf("ListPendingSyncOps A: %v", err)
	}
	opsB, err := stB.ListPendingSyncOps(ctx, 200)
	if err != nil {
		t.Fatalf("ListPendingSyncOps B: %v", err)
	}

	// Verify emitted op schema & format.
	var foundAliasA, foundAliasB bool
	for _, op := range opsA {
		if op.EntityType == "setting" && op.EntityKey == "app_settings" && op.Field == "sync_member_alias:host-1" && op.OpKind == "set" {
			foundAliasA = true
			if !isKnownSyncOpSchema(op.EntityType, op.EntityKey, op.Field) {
				t.Fatalf("expected isKnownSyncOpSchema=true for %s", op.Field)
			}
			var val string
			if err := json.Unmarshal([]byte(op.ValueJSON), &val); err != nil || val != "办公室主力机" {
				t.Fatalf("unexpected ValueJSON for host-1: %s (err=%v)", op.ValueJSON, err)
			}
		}
		if strings.Contains(op.Field, "syncMemberAliases") {
			t.Fatalf("must not sync whole syncMemberAliases map as single LWW field: %+v", op)
		}
	}
	for _, op := range opsB {
		if op.EntityType == "setting" && op.EntityKey == "app_settings" && op.Field == "sync_member_alias:host-2" && op.OpKind == "set" {
			foundAliasB = true
		}
	}
	if !foundAliasA || !foundAliasB {
		t.Fatalf("missing expected per-member alias ops: foundA=%v foundB=%v", foundAliasA, foundAliasB)
	}

	// Exchange ops: both stores must preserve BOTH concurrent renames and bump MutationSeq!
	seqABefore := stA.MutationSeq()
	sumA, err := stA.ApplyRemoteSyncOpsBatchDetailed(ctx, opsB)
	if err != nil {
		t.Fatalf("A apply opsB: %v", err)
	}
	if !sumA.SettingsChanged || stA.MutationSeq() <= seqABefore {
		t.Fatalf("expected A SettingsChanged=true and MutationSeq bump (before=%d after=%d sum=%+v)", seqABefore, stA.MutationSeq(), sumA)
	}

	seqBBefore := stB.MutationSeq()
	sumB, err := stB.ApplyRemoteSyncOpsBatchDetailed(ctx, opsA)
	if err != nil {
		t.Fatalf("B apply opsA: %v", err)
	}
	if !sumB.SettingsChanged || stB.MutationSeq() <= seqBBefore {
		t.Fatalf("expected B SettingsChanged=true and MutationSeq bump (before=%d after=%d sum=%+v)", seqBBefore, stB.MutationSeq(), sumB)
	}

	cfgA, err := stA.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings A: %v", err)
	}
	cfgB, err := stB.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings B: %v", err)
	}
	for name, cfg := range map[string]domain.AppSettings{"A": cfgA, "B": cfgB} {
		if cfg.SyncMemberAliases["host-1"] != "办公室主力机" || cfg.SyncMemberAliases["host-2"] != "家里 MacBook" {
			t.Fatalf("store %s lost concurrent member alias: %+v", name, cfg.SyncMemberAliases)
		}
	}

	// Mark existing ops uploaded on B, then clear host-1 on B with a strictly newer HLC.
	var uploadedIDs []string
	for _, op := range opsB {
		uploadedIDs = append(uploadedIDs, op.OpID)
	}
	if err := stB.MarkSyncOpsUploaded(ctx, uploadedIDs); err != nil {
		t.Fatalf("MarkSyncOpsUploaded B: %v", err)
	}
	stB.SetSyncRecorder("host-b", makeTestHLCClock("host-b", 1700000099000))
	if _, err := stB.SetSyncMemberAlias(ctx, "host-1", ""); err != nil {
		t.Fatalf("B clear host-1: %v", err)
	}
	clearOpsB, err := stB.ListPendingSyncOps(ctx, 50)
	if err != nil {
		t.Fatalf("ListPendingSyncOps B after clear: %v", err)
	}
	var clearOp domain.SyncOp
	for _, op := range clearOpsB {
		if op.Field == "sync_member_alias:host-1" {
			clearOp = op
		}
	}
	if clearOp.OpID == "" || clearOp.ValueJSON != `""` {
		t.Fatalf("expected clear op with empty JSON string value, got %+v", clearOp)
	}

	// Apply clear op to A -> host-1 deleted, host-2 preserved.
	applied, err := stA.ApplyRemoteSyncOp(ctx, clearOp)
	if err != nil || !applied {
		t.Fatalf("A apply clearOp: applied=%v err=%v", applied, err)
	}
	cfgA, err = stA.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings A after clear: %v", err)
	}
	if _, exists := cfgA.SyncMemberAliases["host-1"]; exists {
		t.Fatalf("expected host-1 deleted on A after clear op, got %+v", cfgA.SyncMemberAliases)
	}
	if cfgA.SyncMemberAliases["host-2"] != "家里 MacBook" {
		t.Fatalf("expected host-2 preserved on A, got %+v", cfgA.SyncMemberAliases)
	}

	// Replaying stale older rename op for host-1 must be ignored by LWW field clock.
	for _, op := range opsA {
		if op.Field == "sync_member_alias:host-1" {
			staleApplied, err := stA.ApplyRemoteSyncOp(ctx, op)
			if err != nil {
				t.Fatalf("stale apply err: %v", err)
			}
			if staleApplied {
				t.Fatalf("expected stale rename op to be rejected by LWW clock")
			}
		}
	}
}

func TestSyncMemberAliasExportBaselineOps(t *testing.T) {
	ctx := context.Background()
	stA, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	defer stA.Close()
	stA.SetSyncRecorder("host-a", makeTestHLCClock("host-a", 1700000005000))

	if _, err := stA.SetSyncMemberAlias(ctx, "host-a", "设计工作站"); err != nil {
		t.Fatalf("set host-a: %v", err)
	}
	if _, err := stA.SetSyncMemberAlias(ctx, "host-b", "出差轻薄本"); err != nil {
		t.Fatalf("set host-b: %v", err)
	}

	baseline, err := stA.ExportBaselineOps(ctx, "host-a", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps: %v", err)
	}

	var aliasOps []domain.SyncOp
	for _, op := range baseline {
		if op.EntityType == "setting" && op.EntityKey == "app_settings" && strings.HasPrefix(op.Field, "sync_member_alias:") {
			aliasOps = append(aliasOps, op)
		}
	}
	if len(aliasOps) != 2 {
		t.Fatalf("expected 2 alias baseline ops, got %d (%+v)", len(aliasOps), aliasOps)
	}

	// Apply baseline ops to a fresh store C.
	stC, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open C: %v", err)
	}
	defer stC.Close()
	if _, err := stC.ApplyRemoteSyncOpsBatch(ctx, baseline); err != nil {
		t.Fatalf("C apply baseline: %v", err)
	}
	cfgC, err := stC.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings C: %v", err)
	}
	if cfgC.SyncMemberAliases["host-a"] != "设计工作站" || cfgC.SyncMemberAliases["host-b"] != "出差轻薄本" {
		t.Fatalf("fresh store C missing exported aliases: %+v", cfgC.SyncMemberAliases)
	}
}
