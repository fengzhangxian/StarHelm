package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/updater"
)

func TestWave3ContractsAndCompareVersions(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)

	// 1. Omitted when empty for backward compatibility.
	rawArchive, _ := json.Marshal(domain.ReleaseVersionArchive{Version: "v1.4.0", Conclusion: "ok", ReleasedAt: now, UpdatedAt: now})
	if strings.Contains(string(rawArchive), "deletedAt") {
		t.Fatalf("expected ReleaseVersionArchive.deletedAt omitted when nil, got: %s", string(rawArchive))
	}
	rawSample, _ := json.Marshal(domain.DingTalkVoiceSample{ID: "s1", Text: "收到", SentAt: now})
	if strings.Contains(string(rawSample), "deletedAt") {
		t.Fatalf("expected DingTalkVoiceSample.deletedAt omitted when nil, got: %s", string(rawSample))
	}
	rawPeer, _ := json.Marshal(domain.SyncPeerProfile{HostID: "h1", HostName: "PC-1", Role: domain.SyncRoleDesktopAdmin, LastHeartbeat: now})
	for _, fld := range []string{"updateState", "updateProgress", "updateTargetVersion", "updateError"} {
		if strings.Contains(string(rawPeer), fld) {
			t.Fatalf("expected SyncPeerProfile.%s omitted when empty, got: %s", fld, string(rawPeer))
		}
	}

	// 2. Round-trip when populated.
	arch := domain.ReleaseVersionArchive{Version: "v1.4.0", Conclusion: "ok", ReleasedAt: now, UpdatedAt: now, DeletedAt: &now}
	b, _ := json.Marshal(arch)
	var archOut domain.ReleaseVersionArchive
	if err := json.Unmarshal(b, &archOut); err != nil || archOut.DeletedAt == nil || !archOut.DeletedAt.Equal(now) {
		t.Fatalf("ReleaseVersionArchive round-trip failed: err=%v out=%+v", err, archOut)
	}

	sample := domain.DingTalkVoiceSample{ID: "s1", Text: "好的", SentAt: now, DeletedAt: &now}
	b, _ = json.Marshal(sample)
	var sampleOut domain.DingTalkVoiceSample
	if err := json.Unmarshal(b, &sampleOut); err != nil || sampleOut.DeletedAt == nil || !sampleOut.DeletedAt.Equal(now) {
		t.Fatalf("DingTalkVoiceSample round-trip failed: err=%v out=%+v", err, sampleOut)
	}

	peer := domain.SyncPeerProfile{
		HostID:              "h1",
		HostName:            "PC-1",
		Role:                domain.SyncRoleDesktopAdmin,
		LastHeartbeat:       now,
		UpdateState:         "downloading",
		UpdateProgress:      42,
		UpdateTargetVersion: "v0.1.224",
		UpdateError:         "",
		UpdateUpdatedAt:     now,
	}
	b, _ = json.Marshal(peer)
	var peerOut domain.SyncPeerProfile
	if err := json.Unmarshal(b, &peerOut); err != nil || peerOut.UpdateState != "downloading" || peerOut.UpdateProgress != 42 || peerOut.UpdateTargetVersion != "v0.1.224" {
		t.Fatalf("SyncPeerProfile round-trip failed: err=%v out=%+v", err, peerOut)
	}

	cmd := domain.RemoteUpdateCommand{
		RequestID:           "req-1",
		TargetHostID:        "host-b",
		TargetVersion:       "v0.1.224",
		Force:               true,
		RequestedByHostID:   "host-a",
		RequestedByHostName: "Host-A",
		RequestedAt:         now,
		ExpiresAt:           now.Add(15 * time.Minute),
	}
	b, _ = json.Marshal(cmd)
	var cmdOut domain.RemoteUpdateCommand
	if err := json.Unmarshal(b, &cmdOut); err != nil || cmdOut.RequestID != "req-1" || cmdOut.TargetHostID != "host-b" || !cmdOut.Force {
		t.Fatalf("RemoteUpdateCommand round-trip failed: err=%v out=%+v", err, cmdOut)
	}

	// 3. updater.CompareVersions checks.
	if got := updater.CompareVersions("v0.1.223", "0.1.221"); got != 1 {
		t.Fatalf("expected v0.1.223 > 0.1.221 (1), got %d", got)
	}
	if got := updater.CompareVersions("0.1.221", "v0.1.223"); got != -1 {
		t.Fatalf("expected 0.1.221 < v0.1.223 (-1), got %d", got)
	}
	if got := updater.CompareVersions("v0.1.223", "0.1.223"); got != 0 {
		t.Fatalf("expected v0.1.223 == 0.1.223 (0), got %d", got)
	}
	if got := updater.CompareVersions("v0.1.223-rc.1+build1", "v0.1.223"); got != -1 {
		t.Fatalf("expected prerelease < release (-1), got %d", got)
	}
	if got := updater.CompareVersions("v0.1.223+meta1", "0.1.223+meta2"); got != 0 {
		t.Fatalf("expected build metadata ignored (0), got %d", got)
	}
}

func TestWave3ExportBaselineTaskRunsAndReferencedChatSessionBlobs(t *testing.T) {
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

	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	deltaPaused := strings.Repeat("a", 64)
	deltaDoneOld := strings.Repeat("b", 64)
	deltaDoneNew := strings.Repeat("c", 64)
	chatQueuedBlob := strings.Repeat("d", 64)

	runs := []domain.TaskRunProjection{
		{RunID: "run-running", SyncKey: "local:t1", OwnerHostID: "host-a", OwnerHostName: "A", Status: domain.StatusRunning, HeartbeatAt: base.Add(5 * time.Minute), UpdatedAt: base.Add(5 * time.Minute)},
		{RunID: "run-needsme", SyncKey: "local:t2", OwnerHostID: "host-a", OwnerHostName: "A", Status: domain.StatusNeedsMe, HeartbeatAt: base.Add(4 * time.Minute), UpdatedAt: base.Add(4 * time.Minute)},
		{RunID: "run-paused-delta", SyncKey: "local:t1", OwnerHostID: "host-a", OwnerHostName: "A", Status: domain.StatusPaused, RepoCanonicalID: "git:repo1", DeltaBlobSHA256: deltaPaused, HeartbeatAt: base.Add(3 * time.Minute), UpdatedAt: base.Add(3 * time.Minute)},
		{RunID: "run-review", SyncKey: "local:t3", OwnerHostID: "host-a", OwnerHostName: "A", Status: domain.StatusReview, HeartbeatAt: base.Add(6 * time.Minute), UpdatedAt: base.Add(6 * time.Minute)},
		{RunID: "run-done-old-delta", SyncKey: "local:t4", OwnerHostID: "host-a", OwnerHostName: "A", Status: domain.StatusDone, RepoCanonicalID: "git:repo1", DeltaBlobSHA256: deltaDoneOld, HeartbeatAt: base.Add(1 * time.Minute), UpdatedAt: base.Add(1 * time.Minute)},
		{RunID: "run-done-new-delta", SyncKey: "local:t4", OwnerHostID: "host-a", OwnerHostName: "A", Status: domain.StatusDone, RepoCanonicalID: "git:repo1", DeltaBlobSHA256: deltaDoneNew, HeartbeatAt: base.Add(7 * time.Minute), UpdatedAt: base.Add(7 * time.Minute)},
		{RunID: "run-done-nodelta", SyncKey: "local:t5", OwnerHostID: "host-a", OwnerHostName: "A", Status: domain.StatusDone, HeartbeatAt: base.Add(8 * time.Minute), UpdatedAt: base.Add(8 * time.Minute)},
	}
	for _, r := range runs {
		if err := stA.UpsertTaskRun(ctx, r); err != nil {
			t.Fatalf("UpsertTaskRun %s: %v", r.RunID, err)
		}
	}

	// Save a chat session with a queued message carrying a blobSha256 attachment.
	if err := stA.SaveChatSession(ctx, domain.ChatSession{
		ID:    "sess-blob-1",
		Title: "Queued Blob Test",
		QueuedMessages: []domain.ChatQueuedMessage{
			{
				ID:      "qm-1",
				Content: "check image",
				Attachments: []domain.ChatAttachment{
					{ID: "att-1", Name: "pic.png", Path: `D:\local\secret\pic.png`, BlobSHA256: chatQueuedBlob},
				},
				CreatedAt: base,
			},
		},
		CreatedAt: base,
		UpdatedAt: base,
	}); err != nil {
		t.Fatalf("SaveChatSession: %v", err)
	}

	// Verify ListReferencedBlobHashes scans chat_sessions payload_json.
	refsA, err := stA.ListReferencedBlobHashes(ctx)
	if err != nil {
		t.Fatalf("ListReferencedBlobHashes A: %v", err)
	}
	if !refsA[chatQueuedBlob] {
		t.Fatalf("expected chat_sessions queued attachment blob %s to be referenced", chatQueuedBlob)
	}
	if !refsA[deltaPaused] || !refsA[deltaDoneNew] {
		t.Fatalf("expected task_runs delta blobs to be referenced")
	}

	// Export baseline ops and verify task_runs coverage.
	ops, err := stA.ExportBaselineOps(ctx, "host-a", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps: %v", err)
	}
	exportedRuns := map[string]bool{}
	for _, op := range ops {
		if op.EntityType == "run" && op.Field == "projection" {
			exportedRuns[op.EntityKey] = true
		}
	}
	for _, want := range []string{"run-running", "run-needsme", "run-paused-delta", "run-review", "run-done-new-delta"} {
		if !exportedRuns[want] {
			t.Fatalf("expected ExportBaselineOps to include run %q, got %v", want, exportedRuns)
		}
	}
	if exportedRuns["run-done-nodelta"] {
		t.Fatalf("did not expect done run without delta to be exported")
	}
	if exportedRuns["run-done-old-delta"] {
		t.Fatalf("did not expect superseded older done delta run to be exported")
	}

	// Apply baseline ops to Store B and verify Store B restores runs & preserves delta/chat blobs in GC refs.
	if _, err := stB.ApplyRemoteSyncOpsBatchDetailed(ctx, ops); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatchDetailed B: %v", err)
	}
	t1Runs, err := stB.ListTaskRunsBySyncKey(ctx, "local:t1")
	if err != nil || len(t1Runs) != 2 {
		t.Fatalf("expected 2 runs for local:t1 on B, got len=%d err=%v", len(t1Runs), err)
	}
	refsB, err := stB.ListReferencedBlobHashes(ctx)
	if err != nil {
		t.Fatalf("ListReferencedBlobHashes B: %v", err)
	}
	if !refsB[deltaPaused] || !refsB[deltaDoneNew] || !refsB[chatQueuedBlob] {
		t.Fatalf("expected Store B to preserve delta & chat_sessions blobs after baseline import: refs=%v", refsB)
	}
}

func TestWave3ResetSyncableTablesClearsSharedKVWhitelistAndPreservesLocalKV(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Seed app_settings, a local migration marker, and all 13 sharedKVWhitelist keys.
	cfg := domain.DefaultSettings()
	cfg.ThemeID = "midnight-custom"
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	if err := st.SetKV(ctx, "local_migration_v1_done", "true"); err != nil {
		t.Fatalf("SetKV local marker: %v", err)
	}
	if len(sharedKVWhitelist) != 13 {
		t.Fatalf("expected 13 sharedKVWhitelist keys, got %d", len(sharedKVWhitelist))
	}
	for k := range sharedKVWhitelist {
		if err := st.SetKV(ctx, k, `["dirty"]`); err != nil {
			t.Fatalf("SetKV %s: %v", k, err)
		}
	}

	if err := st.ResetSyncableTablesForSpaceJoin(ctx); err != nil {
		t.Fatalf("ResetSyncableTablesForSpaceJoin: %v", err)
	}

	// All 13 shared KV keys must be cleared.
	for k := range sharedKVWhitelist {
		v, err := st.GetKV(ctx, k)
		if err != nil {
			t.Fatalf("GetKV %s: %v", k, err)
		}
		if v != "" {
			t.Fatalf("expected shared KV %q to be cleared after reset, still got %q", k, v)
		}
	}

	// Local app_settings and one-time local migration markers must be preserved.
	gotCfg, err := st.LoadSettings(ctx)
	if err != nil || gotCfg.ThemeID != "midnight-custom" {
		t.Fatalf("expected app_settings preserved after reset, got theme=%q err=%v", gotCfg.ThemeID, err)
	}
	marker, err := st.GetKV(ctx, "local_migration_v1_done")
	if err != nil || marker != "true" {
		t.Fatalf("expected local migration marker preserved, got %q err=%v", marker, err)
	}
}

func TestWave3SoftDeleteMergeReleaseArchivesAndVoiceSamplesAndSummaryFlags(t *testing.T) {
	ctx := context.Background()
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	t1 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(10 * time.Minute)

	// 1. release_version_archives soft-delete merge (newer deletedAt + same-timestamp tie + non-resurrection).
	liveArchives, _ := json.Marshal([]domain.ReleaseVersionArchive{
		{Version: "v1.4.0", Conclusion: "发布完成", ReleasedAt: t1, UpdatedAt: t1},
		{Version: "v1.4.1", Conclusion: "热修完成", ReleasedAt: t1, UpdatedAt: t1},
	})
	deletedArchives, _ := json.Marshal([]domain.ReleaseVersionArchive{
		{Version: "v1.4.0", Conclusion: "发布完成", ReleasedAt: t1, UpdatedAt: t1, DeletedAt: &t2},
		{Version: "v1.4.1", Conclusion: "热修完成", ReleasedAt: t1, UpdatedAt: t1, DeletedAt: &t1}, // exact timestamp tie
	})
	if err := st.SetKV(ctx, "release_version_archives", string(liveArchives)); err != nil {
		t.Fatalf("SetKV archives: %v", err)
	}

	opDelArch := domain.SyncOp{
		OpID:       "op-arch-del",
		HLC:        FormatHistoricalHLC(t2, 1, "host-b"),
		HostID:     "host-b",
		EntityType: "setting",
		EntityKey:  "kv:release_version_archives",
		Field:      "value",
		OpKind:     "set",
		ValueJSON:  marshalJSONString(string(deletedArchives)),
		CreatedAt:  t2,
	}
	if _, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{opDelArch}); err != nil {
		t.Fatalf("apply deleted archives: %v", err)
	}
	// Replay stale non-deleted archive from an older host with higher HLC: soft delete must NOT resurrect!
	opStaleArch := domain.SyncOp{
		OpID:       "op-arch-stale",
		HLC:        FormatHistoricalHLC(t2.Add(time.Minute), 2, "host-c"),
		HostID:     "host-c",
		EntityType: "setting",
		EntityKey:  "kv:release_version_archives",
		Field:      "value",
		OpKind:     "set",
		ValueJSON:  marshalJSONString(string(liveArchives)),
		CreatedAt:  t2.Add(time.Minute),
	}
	if _, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{opStaleArch}); err != nil {
		t.Fatalf("apply stale archives: %v", err)
	}
	rawArch, _ := st.GetKV(ctx, "release_version_archives")
	var gotArch []domain.ReleaseVersionArchive
	if err := json.Unmarshal([]byte(rawArch), &gotArch); err != nil || len(gotArch) != 2 {
		t.Fatalf("unmarshal merged archives failed: err=%v raw=%s", err, rawArch)
	}
	for _, a := range gotArch {
		if a.DeletedAt == nil {
			t.Fatalf("expected archive %s to remain soft-deleted, got %+v", a.Version, a)
		}
	}

	// 2. dingtalk_voice_samples_v1 soft-delete merge + DingTalkVoiceChanged summary flag.
	liveSamples, _ := json.Marshal([]domain.DingTalkVoiceSample{
		{ID: "vs-1", Text: "收到，马上处理", SentAt: t1},
		{ID: "vs-2", Text: "没问题", SentAt: t1},
	})
	deletedSamples, _ := json.Marshal([]domain.DingTalkVoiceSample{
		{ID: "vs-1", Text: "收到，马上处理", SentAt: t1, DeletedAt: &t2},
		{ID: "vs-2", Text: "没问题", SentAt: t1, DeletedAt: &t1}, // tie: soft-delete wins
	})
	if err := st.SetKV(ctx, "dingtalk_voice_samples_v1", string(liveSamples)); err != nil {
		t.Fatalf("SetKV voice samples: %v", err)
	}
	opVoice := domain.SyncOp{
		OpID:       "op-voice-del",
		HLC:        FormatHistoricalHLC(t2, 3, "host-b"),
		HostID:     "host-b",
		EntityType: "setting",
		EntityKey:  "kv:dingtalk_voice_samples_v1",
		Field:      "value",
		OpKind:     "set",
		ValueJSON:  marshalJSONString(string(deletedSamples)),
		CreatedAt:  t2,
	}
	sumVoice, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{opVoice})
	if err != nil {
		t.Fatalf("apply voice samples: %v", err)
	}
	if !sumVoice.DingTalkVoiceChanged {
		t.Fatalf("expected summary.DingTalkVoiceChanged=true")
	}
	// Replay non-deleted samples -> must stay soft-deleted.
	opVoiceStale := domain.SyncOp{
		OpID:       "op-voice-stale",
		HLC:        FormatHistoricalHLC(t2.Add(time.Minute), 4, "host-c"),
		HostID:     "host-c",
		EntityType: "setting",
		EntityKey:  "kv:dingtalk_voice_samples_v1",
		Field:      "value",
		OpKind:     "set",
		ValueJSON:  marshalJSONString(string(liveSamples)),
		CreatedAt:  t2.Add(time.Minute),
	}
	if _, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{opVoiceStale}); err != nil {
		t.Fatalf("apply stale voice samples: %v", err)
	}
	rawVoice, _ := st.GetKV(ctx, "dingtalk_voice_samples_v1")
	var gotSamples []domain.DingTalkVoiceSample
	if err := json.Unmarshal([]byte(rawVoice), &gotSamples); err != nil || len(gotSamples) != 2 {
		t.Fatalf("unmarshal merged samples failed: err=%v raw=%s", err, rawVoice)
	}
	for _, s := range gotSamples {
		if s.DeletedAt == nil {
			t.Fatalf("expected voice sample %s to remain soft-deleted, got %+v", s.ID, s)
		}
	}

	// 3. app_settings known field sets SettingsChanged=true; unknown field does NOT.
	sumSettings, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{
		{
			OpID:       "op-set-1",
			HLC:        FormatHistoricalHLC(t2, 5, "host-b"),
			HostID:     "host-b",
			EntityType: "setting",
			EntityKey:  "app_settings",
			Field:      "dndEnabled",
			OpKind:     "set",
			ValueJSON:  "true",
			CreatedAt:  t2,
		},
	})
	if err != nil || !sumSettings.SettingsChanged {
		t.Fatalf("expected SettingsChanged=true for known app_settings field, sum=%+v err=%v", sumSettings, err)
	}
	sumUnknown, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{
		{
			OpID:       "op-set-unknown",
			HLC:        FormatHistoricalHLC(t2, 6, "host-b"),
			HostID:     "host-b",
			EntityType: "setting",
			EntityKey:  "app_settings",
			Field:      "futureSettingFieldV99",
			OpKind:     "set",
			ValueJSON:  `"abc"`,
			CreatedAt:  t2,
		},
	})
	if err != nil || sumUnknown.SettingsChanged {
		t.Fatalf("expected SettingsChanged=false for unknown app_settings field, sum=%+v err=%v", sumUnknown, err)
	}

	// 4. host_cmd / remote_update populates RemoteUpdateCommands and preserves raw op as uploaded.
	cmd := domain.RemoteUpdateCommand{
		RequestID:     "upd-req-99",
		TargetHostID:  "host-a",
		TargetVersion: "v0.1.225",
		Force:         true,
		RequestedAt:   t2,
		ExpiresAt:     t2.Add(15 * time.Minute),
	}
	cmdOp := domain.SyncOp{
		OpID:       "op-host-cmd-1",
		HLC:        FormatHistoricalHLC(t2, 7, "host-b"),
		HostID:     "host-b",
		EntityType: "host_cmd",
		EntityKey:  "host-a",
		Field:      "remote_update",
		OpKind:     "set",
		ValueJSON:  marshalJSONString(cmd),
		CreatedAt:  t2,
	}
	sumCmd, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{cmdOp})
	if err != nil {
		t.Fatalf("apply host_cmd: %v", err)
	}
	if len(sumCmd.RemoteUpdateCommands) != 1 || sumCmd.RemoteUpdateCommands[0].RequestID != "upd-req-99" {
		t.Fatalf("expected 1 RemoteUpdateCommand, got %+v", sumCmd.RemoteUpdateCommands)
	}
	pending, err := st.CountPendingSyncOps(ctx)
	if err != nil || pending != 0 {
		t.Fatalf("expected preserved host_cmd op to have uploaded=1 (0 pending), got pending=%d err=%v", pending, err)
	}
	// Verify RemoteSyncChangeSummary.Merge deduplicates RemoteUpdateCommands.
	var merged RemoteSyncChangeSummary
	merged.Merge(sumCmd)
	merged.Merge(sumCmd)
	if len(merged.RemoteUpdateCommands) != 1 {
		t.Fatalf("expected deduplicated RemoteUpdateCommands=1 after Merge, got %d", len(merged.RemoteUpdateCommands))
	}
}

func TestWave3SharedAppSettings14KeysAndCredentialsExplicitClear(t *testing.T) {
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

	var seqA uint16
	stA.SetSyncRecorder("host-a", func() string {
		seqA++
		return FormatHistoricalHLC(time.Now().UTC(), seqA, "host-a")
	})
	stA.SetSyncCredentialsEnabled(true)
	stB.SetSyncCredentialsEnabled(true)

	cfgA := domain.DefaultSettings()
	cfgA.DidaAuthMode = "token"
	cfgA.DidaEndpoint = "https://dida.example/api"
	cfgA.YunxiaoEndpoint = "https://yx.example/mcp"
	cfgA.DingTalkMode = "mcp"
	cfgA.DingTalkMCPEndpoint = "https://dt.example/mcp"
	cfgA.DingTalkAgentStation = "codex"
	cfgA.PolishAgentStation = "claude"
	cfgA.SplitMaxConcurrency = 6
	cfgA.DNDEnabled = true
	cfgA.DNDStart = "23:00"
	cfgA.DNDEnd = "07:30"
	cfgA.DidaSyncIntervalSec = 60
	cfgA.YunxiaoSyncIntervalSec = 120
	cfgA.YunxiaoPerPage = 50
	cfgA.DWSPath = `C:\local\dws.exe` // local path must NEVER sync
	cfgA.YunxiaoToken = "yx-secret-1"
	cfgA.DidaToken = "dida-secret-1"
	cfgA.CustomAgents = []domain.CustomAgentConfig{
		{ID: "ag-1", Name: "Agent 1", APIKey: "sk-ag-1"},
	}

	if err := stA.SaveSettings(ctx, cfgA); err != nil {
		t.Fatalf("SaveSettings A #1: %v", err)
	}
	ops1, err := stA.ListPendingSyncOps(ctx, 200)
	if err != nil || len(ops1) == 0 {
		t.Fatalf("ListPendingSyncOps #1: len=%d err=%v", len(ops1), err)
	}
	if _, err := stB.ApplyRemoteSyncOpsBatchDetailed(ctx, ops1); err != nil {
		t.Fatalf("Apply ops1 to B: %v", err)
	}
	ids1 := make([]string, len(ops1))
	for i, op := range ops1 {
		ids1[i] = op.OpID
	}
	_ = stA.MarkSyncOpsUploaded(ctx, ids1)

	gotB, err := stB.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings B #1: %v", err)
	}
	if gotB.DidaAuthMode != "token" || gotB.DidaEndpoint != "https://dida.example/api" ||
		gotB.YunxiaoEndpoint != "https://yx.example/mcp" || gotB.DingTalkMode != "mcp" ||
		gotB.DingTalkMCPEndpoint != "https://dt.example/mcp" || gotB.DingTalkAgentStation != "codex" ||
		gotB.PolishAgentStation != "claude" || gotB.SplitMaxConcurrency != 6 ||
		!gotB.DNDEnabled || gotB.DNDStart != "23:00" || gotB.DNDEnd != "07:30" ||
		gotB.DidaSyncIntervalSec != 60 || gotB.YunxiaoSyncIntervalSec != 120 || gotB.YunxiaoPerPage != 50 {
		t.Fatalf("missing synced shared settings on B: %+v", gotB)
	}
	if gotB.DWSPath != "" {
		t.Fatalf("expected local DWSPath not to sync, got %q", gotB.DWSPath)
	}
	if gotB.YunxiaoToken != "yx-secret-1" || gotB.DidaToken != "dida-secret-1" || len(gotB.CustomAgents) != 1 || gotB.CustomAgents[0].APIKey != "sk-ag-1" {
		t.Fatalf("expected credentials synced to B, got yx=%q dida=%q agents=%+v", gotB.YunxiaoToken, gotB.DidaToken, gotB.CustomAgents)
	}

	// Now explicitly clear YunxiaoToken & CustomAgents[0].APIKey on A while keeping DidaToken.
	cfgA.YunxiaoToken = ""
	cfgA.CustomAgents[0].APIKey = ""
	if err := stA.SaveSettings(ctx, cfgA); err != nil {
		t.Fatalf("SaveSettings A #2: %v", err)
	}
	ops2, err := stA.ListPendingSyncOps(ctx, 200)
	if err != nil || len(ops2) == 0 {
		t.Fatalf("ListPendingSyncOps #2: len=%d err=%v", len(ops2), err)
	}
	if _, err := stB.ApplyRemoteSyncOpsBatchDetailed(ctx, ops2); err != nil {
		t.Fatalf("Apply ops2 to B: %v", err)
	}
	gotB2, err := stB.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings B #2: %v", err)
	}
	if gotB2.YunxiaoToken != "" {
		t.Fatalf("expected YunxiaoToken cleared via ExplicitClear, got %q", gotB2.YunxiaoToken)
	}
	if gotB2.CustomAgents[0].APIKey != "" {
		t.Fatalf("expected customAgentKey:ag-1 cleared via ExplicitClear, got %q", gotB2.CustomAgents[0].APIKey)
	}
	if gotB2.DidaToken != "dida-secret-1" {
		t.Fatalf("expected DidaToken preserved, got %q", gotB2.DidaToken)
	}

	// Backward compatibility: older node sends credentials bundle without ExplicitClear -> must NOT wipe DidaToken.
	legacyOp := domain.SyncOp{
		OpID:       "op-legacy-creds",
		HLC:        FormatHistoricalHLC(time.Now().UTC().Add(time.Minute), 99, "host-old"),
		HostID:     "host-old",
		EntityType: "setting",
		EntityKey:  "app_settings",
		Field:      "credentials",
		OpKind:     "set",
		ValueJSON:  `{"polishApiKey":"pk-legacy-1"}`,
		CreatedAt:  time.Now().UTC().Add(time.Minute),
	}
	if _, err := stB.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{legacyOp}); err != nil {
		t.Fatalf("apply legacy creds op: %v", err)
	}
	gotB3, _ := stB.LoadSettings(ctx)
	if gotB3.DidaToken != "dida-secret-1" || gotB3.PolishAPIKey != "pk-legacy-1" {
		t.Fatalf("legacy creds compat broken: dida=%q polish=%q", gotB3.DidaToken, gotB3.PolishAPIKey)
	}
}

func TestWave3ScheduledDispatchSanitizationAndChatSessionQueuedPaths(t *testing.T) {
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

	var seqA uint16
	stA.SetSyncRecorder("host-a", func() string {
		seqA++
		return FormatHistoricalHLC(time.Now().UTC(), seqA, "host-a")
	})

	now := time.Now().UTC().Truncate(time.Second)
	schedAt := now.Add(time.Hour)

	// Pre-populate tasks on Host B with different local IDs but identical external sync_keys.
	depB := domain.Task{ID: "local-b-dep", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "YX-DEP", Title: "Dep", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
	refB1 := domain.Task{ID: "local-b-ref1", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "YX-REF1", Title: "Ref1", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
	refB2 := domain.Task{ID: "local-b-ref2", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "YX-REF2", Title: "Ref2", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
	for _, tk := range []domain.Task{depB, refB1, refB2} {
		if err := stB.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask B %s: %v", tk.ID, err)
		}
	}

	// Host A creates matching dependency/reference tasks with its own local IDs.
	depA := domain.Task{ID: "local-a-dep", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "YX-DEP", Title: "Dep", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
	refA1 := domain.Task{ID: "local-a-ref1", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "YX-REF1", Title: "Ref1", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
	refA2 := domain.Task{ID: "local-a-ref2", Source: domain.SourceYunxiao, SourceOrgID: "org1", ExternalID: "YX-REF2", Title: "Ref2", Status: domain.StatusInbox, CreatedAt: now, UpdatedAt: now}
	for _, tk := range []domain.Task{depA, refA1, refA2} {
		if err := stA.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask A %s: %v", tk.ID, err)
		}
	}

	// Code task ScheduledDispatch: local RepoPath must be stripped, RepoCanonicalID preserved, FKs translated.
	mainA := domain.Task{
		ID:                  "local-a-main",
		Source:              domain.SourceYunxiao,
		SourceOrgID:         "org1",
		ExternalID:          "YX-MAIN",
		Title:               "Main Scheduled",
		Status:              domain.StatusInbox,
		ScheduledDispatchAt: &schedAt,
		ScheduledDispatch: &domain.DispatchRequest{
			TaskIDs:          []string{"local-a-main"},
			StationID:        domain.StationCodex,
			RepoPath:         `D:\secret\host-a\repo`,
			RepoCanonicalID:  "git:github.com/org/repo",
			IsCodeTask:       true,
			DependsOnTaskID:  depA.ID,
			ReferenceTaskIDs: []string{refA1.ID, refA2.ID},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	nonCodeA := domain.Task{
		ID:                  "local-a-noncode",
		Source:              domain.SourceYunxiao,
		SourceOrgID:         "org1",
		ExternalID:          "YX-NONCODE",
		Title:               "NonCode Scheduled",
		Status:              domain.StatusInbox,
		ScheduledDispatchAt: &schedAt,
		ScheduledDispatch: &domain.DispatchRequest{
			TaskIDs:    []string{"local-a-noncode"},
			StationID:  domain.StationCodex,
			RepoPath:   "__noncode__",
			IsCodeTask: false,
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := stA.SaveTask(ctx, mainA); err != nil {
		t.Fatalf("SaveTask mainA: %v", err)
	}
	if err := stA.SaveTask(ctx, nonCodeA); err != nil {
		t.Fatalf("SaveTask nonCodeA: %v", err)
	}

	// Chat session with queued message attachment local Path.
	sessA := domain.ChatSession{
		ID:       "chat-q-1",
		Title:    "Queued Path Strip",
		RepoPath: `D:\secret\repo`,
		QueuedMessages: []domain.ChatQueuedMessage{
			{
				ID:      "qm-path-1",
				Content: "hi",
				Attachments: []domain.ChatAttachment{
					{ID: "ca-1", Name: "doc.pdf", Path: `C:\Users\alice\doc.pdf`, BlobSHA256: strings.Repeat("f", 64)},
				},
				CreatedAt: now,
			},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := stA.SaveChatSession(ctx, sessA); err != nil {
		t.Fatalf("SaveChatSession: %v", err)
	}
	// Verify caller slice was not mutated.
	if sessA.QueuedMessages[0].Attachments[0].Path != `C:\Users\alice\doc.pdf` {
		t.Fatalf("SaveChatSession mutated caller attachment Path")
	}

	ops, err := stA.ListPendingSyncOps(ctx, 500)
	if err != nil {
		t.Fatalf("ListPendingSyncOps: %v", err)
	}
	// Verify outbound ops contain no leaked local paths and carry sync_keys for ScheduledDispatch FKs.
	checkedMainOp := false
	checkedNonCodeOp := false
	checkedChatOp := false
	for _, op := range ops {
		if op.EntityType == "task" && op.Field == "scheduled_dispatch" {
			var sd domain.DispatchRequest
			if err := json.Unmarshal([]byte(op.ValueJSON), &sd); err != nil {
				t.Fatalf("unmarshal scheduled_dispatch op: %v", err)
			}
			if op.EntityKey == "yunxiao:org1:YX-MAIN" {
				checkedMainOp = true
				if sd.RepoPath != "" {
					t.Fatalf("expected outbound ScheduledDispatch.RepoPath stripped, got %q", sd.RepoPath)
				}
				if sd.RepoCanonicalID != "git:github.com/org/repo" {
					t.Fatalf("expected RepoCanonicalID preserved, got %q", sd.RepoCanonicalID)
				}
				if sd.DependsOnTaskID != "yunxiao:org1:YX-DEP" {
					t.Fatalf("expected outbound DependsOnTaskID sync_key, got %q", sd.DependsOnTaskID)
				}
				if len(sd.ReferenceTaskIDs) != 2 || sd.ReferenceTaskIDs[0] != "yunxiao:org1:YX-REF1" || sd.ReferenceTaskIDs[1] != "yunxiao:org1:YX-REF2" {
					t.Fatalf("expected outbound ReferenceTaskIDs sync_keys, got %v", sd.ReferenceTaskIDs)
				}
			}
			if op.EntityKey == "yunxiao:org1:YX-NONCODE" {
				checkedNonCodeOp = true
				if sd.RepoPath != "__noncode__" {
					t.Fatalf("expected __noncode__ RepoPath preserved, got %q", sd.RepoPath)
				}
			}
		}
		if op.EntityType == "chat" && op.Field == "session" {
			checkedChatOp = true
			if strings.Contains(op.ValueJSON, `C:\\Users\\alice\\doc.pdf`) || strings.Contains(op.ValueJSON, `D:\\secret\\repo`) {
				t.Fatalf("expected chat session op to strip local paths, got %s", op.ValueJSON)
			}
		}
	}
	if !checkedMainOp || !checkedNonCodeOp || !checkedChatOp {
		t.Fatalf("missing expected outbound ops: main=%v noncode=%v chat=%v", checkedMainOp, checkedNonCodeOp, checkedChatOp)
	}

	// Verify ExportBaselineOps also strips chat session QueuedMessages[].Attachments[].Path.
	baseOps, err := stA.ExportBaselineOps(ctx, "host-a", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps: %v", err)
	}
	for _, op := range baseOps {
		if op.EntityType == "chat" && op.Field == "session" {
			if strings.Contains(op.ValueJSON, "doc.pdf") && strings.Contains(op.ValueJSON, "alice") {
				t.Fatalf("ExportBaselineOps leaked queued attachment local path: %s", op.ValueJSON)
			}
		}
	}

	// Apply ops to Host B and verify inbound FK resolution to Host B's local task IDs.
	if _, err := stB.ApplyRemoteSyncOpsBatchDetailed(ctx, ops); err != nil {
		t.Fatalf("ApplyRemoteSyncOpsBatchDetailed B: %v", err)
	}
	mainBID, err := stB.ResolveTaskIDBySyncKey(ctx, "yunxiao:org1:YX-MAIN")
	if err != nil || mainBID == "" {
		t.Fatalf("ResolveTaskIDBySyncKey main: id=%q err=%v", mainBID, err)
	}
	gotMainB, err := stB.GetTask(ctx, mainBID)
	if err != nil || gotMainB == nil || gotMainB.ScheduledDispatch == nil {
		t.Fatalf("GetTask mainB failed: task=%+v err=%v", gotMainB, err)
	}
	if gotMainB.ScheduledDispatch.DependsOnTaskID != depB.ID {
		t.Fatalf("expected inbound DependsOnTaskID=%q, got %q", depB.ID, gotMainB.ScheduledDispatch.DependsOnTaskID)
	}
	if len(gotMainB.ScheduledDispatch.ReferenceTaskIDs) != 2 ||
		gotMainB.ScheduledDispatch.ReferenceTaskIDs[0] != refB1.ID ||
		gotMainB.ScheduledDispatch.ReferenceTaskIDs[1] != refB2.ID {
		t.Fatalf("expected inbound ReferenceTaskIDs=[%s %s], got %v", refB1.ID, refB2.ID, gotMainB.ScheduledDispatch.ReferenceTaskIDs)
	}
	if gotMainB.ScheduledDispatch.RepoPath != "" || gotMainB.ScheduledDispatch.RepoCanonicalID != "git:github.com/org/repo" {
		t.Fatalf("unexpected inbound ScheduledDispatch repo fields: %+v", gotMainB.ScheduledDispatch)
	}

	nonCodeBID, _ := stB.ResolveTaskIDBySyncKey(ctx, "yunxiao:org1:YX-NONCODE")
	gotNonCodeB, _ := stB.GetTask(ctx, nonCodeBID)
	if gotNonCodeB == nil || gotNonCodeB.ScheduledDispatch == nil || gotNonCodeB.ScheduledDispatch.RepoPath != "__noncode__" {
		t.Fatalf("expected inbound __noncode__ preserved, got %+v", gotNonCodeB)
	}
}
