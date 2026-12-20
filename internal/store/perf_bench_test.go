package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
)

func openPerfTestStore(tb testing.TB) *Store {
	tb.Helper()
	st, err := Open(tb.TempDir())
	if err != nil {
		tb.Fatalf("Open store: %v", err)
	}
	tb.Cleanup(func() {
		if err := st.Close(); err != nil {
			tb.Errorf("Close store: %v", err)
		}
	})
	return st
}

// =========================================================================
// Unit Tests: Bugs #3, #4, #5
// =========================================================================

// Bug #3: SetKV("app_settings", ...) must invalidate the decoded settings cache.
func TestBug3_SetKVInvalidatesAppSettingsCache(t *testing.T) {
	ctx := context.Background()
	st := openPerfTestStore(t)

	cfg := domain.DefaultSettings()
	cfg.ThemeID = "initial-theme"
	cfg.MaxConcurrency = 3
	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	// Prime the decoded settings cache.
	loaded, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings #1: %v", err)
	}
	if loaded.ThemeID != "initial-theme" || loaded.MaxConcurrency != 3 {
		t.Fatalf("unexpected initial settings: theme=%q maxConc=%d", loaded.ThemeID, loaded.MaxConcurrency)
	}

	// Mutate app_settings directly through SetKV.
	updated := loaded
	updated.ThemeID = "kv-updated-theme"
	updated.MaxConcurrency = 7
	raw, err := json.Marshal(updated)
	if err != nil {
		t.Fatalf("marshal updated settings: %v", err)
	}
	if err := st.SetKV(ctx, "app_settings", string(raw)); err != nil {
		t.Fatalf("SetKV(app_settings): %v", err)
	}

	// Subsequent LoadSettings MUST reflect the SetKV update (no stale cache).
	after, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings #2: %v", err)
	}
	if after.ThemeID != "kv-updated-theme" || after.MaxConcurrency != 7 {
		t.Fatalf("Bug #3 regression: stale settings cache returned theme=%q maxConc=%d", after.ThemeID, after.MaxConcurrency)
	}
}

// Bug #4: Colliding remote task op with op.HLC <= canonHLC must return applied=false and NOT set TasksChanged=true.
func TestBug4_StaleCollidingTaskOpDoesNotMarkAppliedOrTasksChanged(t *testing.T) {
	ctx := context.Background()
	st := openPerfTestStore(t)

	now := time.Now().UTC()
	hlcNew := FormatHistoricalHLC(now.Add(10*time.Second), 1, "hostA")
	hlcOld := FormatHistoricalHLC(now, 1, "hostB")

	// Create canonical task via remote sync op under sync_key "dingtalk:dida_ext_42" with Source=dida365, ExternalID="ext_42".
	// First apply source + external_id + title at hlcNew under canonical key "dida365:ext_42".
	canonKey := "dida365:ext_42"
	seedOps := []domain.SyncOp{
		{
			OpID:       "op_seed_src",
			HLC:        hlcNew,
			HostID:     "hostA",
			EntityType: "task",
			EntityKey:  canonKey,
			Field:      "source",
			OpKind:     "set",
			ValueJSON:  `"dida365"`,
			CreatedAt:  now.Add(10 * time.Second),
		},
		{
			OpID:       "op_seed_ext",
			HLC:        hlcNew,
			HostID:     "hostA",
			EntityType: "task",
			EntityKey:  canonKey,
			Field:      "external_id",
			OpKind:     "set",
			ValueJSON:  `"ext_42"`,
			CreatedAt:  now.Add(10 * time.Second),
		},
		{
			OpID:       "op_seed_title",
			HLC:        hlcNew,
			HostID:     "hostA",
			EntityType: "task",
			EntityKey:  canonKey,
			Field:      "title",
			OpKind:     "set",
			ValueJSON:  `"Canonical Newer Title"`,
			CreatedAt:  now.Add(10 * time.Second),
		},
	}
	seedSummary, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, seedOps)
	if err != nil {
		t.Fatalf("seed ApplyRemoteSyncOpsBatchDetailed: %v", err)
	}
	if seedSummary.Applied != 3 || !seedSummary.TasksChanged {
		t.Fatalf("unexpected seed summary: %+v", seedSummary)
	}

	// Now send a colliding op with a DIFFERENT sync_key ("yunxiao:org1:ext_42" won't match dida365, so use
	// another dida365-compatible external collision: sync_key "dingtalk:anchor_42" with field="external_id" -> "ext_42"
	// where canonKey already has external_id clock at hlcNew > hlcOld).
	staleCollideOp := domain.SyncOp{
		OpID:       "op_stale_collide",
		HLC:        hlcOld,
		HostID:     "hostB",
		EntityType: "task",
		EntityKey:  "dingtalk:anchor_42",
		Field:      "external_id",
		OpKind:     "set",
		ValueJSON:  `"ext_42"`,
		CreatedAt:  now,
	}

	// Test via batch detailed path.
	summary, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, []domain.SyncOp{staleCollideOp})
	if err != nil {
		t.Fatalf("stale collide ApplyRemoteSyncOpsBatchDetailed: %v", err)
	}
	if summary.Applied != 0 || summary.TasksChanged {
		t.Fatalf("Bug #4 regression (batch): expected Applied=0 TasksChanged=false, got %+v", summary)
	}

	// Test via single-op path as well.
	applied, err := st.ApplyRemoteSyncOp(ctx, staleCollideOp)
	if err != nil {
		t.Fatalf("stale collide ApplyRemoteSyncOp: %v", err)
	}
	if applied {
		t.Fatalf("Bug #4 regression (single): expected applied=false for stale colliding op")
	}

	// Confirm canonical task remained untouched.
	tasks, err := st.ListTasksLight(ctx)
	if err != nil {
		t.Fatalf("ListTasksLight: %v", err)
	}
	if len(tasks) != 1 || tasks[0].Title != "Canonical Newer Title" {
		t.Fatalf("unexpected tasks after stale colliding op: %+v", tasks)
	}
}

// Bug #5: >65,535 exported historical HLCs with the same timestamp must never wrap or duplicate.
func TestBug5_HistoricalHLCAllocatorNoWrapOver65535(t *testing.T) {
	alloc := newHistoricalHLCAllocator("hostX")
	sameTS := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	next := alloc(sameTS)

	const total = 70000
	seen := make(map[string]struct{}, total)
	var prev string
	for i := 0; i < total; i++ {
		hlc := next()
		if _, dup := seen[hlc]; dup {
			t.Fatalf("Bug #5 regression: duplicate HLC %q at index %d", hlc, i)
		}
		seen[hlc] = struct{}{}
		if prev != "" && hlc <= prev {
			t.Fatalf("Bug #5 regression: non-monotonic HLC at index %d: prev=%q cur=%q", i, prev, hlc)
		}
		prev = hlc
	}
	if len(seen) != total {
		t.Fatalf("expected %d unique HLCs, got %d", total, len(seen))
	}
}

// =========================================================================
// Unit Tests: P5 Clone Isolation, P7 jsonEqual, P8 ExportBaselineOps, P6 Queries
// =========================================================================

func TestLoadSettingsCloneIsolation(t *testing.T) {
	ctx := context.Background()
	st := openPerfTestStore(t)

	temp := 0.42
	cfg := domain.DefaultSettings()
	cfg.ThemeID = "obsidian-blue"
	cfg.DidaIncludeLists = []string{"inbox", "work"}
	cfg.DidaPriorities = []int{1, 3, 5}
	cfg.SplitRoles = []domain.SplitRoleConfig{{ID: "be", Label: "Backend", OwnerScope: "self", Tone: "self"}}
	cfg.SplitMemberProfiles = []domain.SplitMemberProfile{{ID: "u1", Name: "Alice", Roles: []string{"be", "ops"}, Responsibility: "core"}}
	cfg.SplitRoleAssignees = map[string]domain.SplitRoleAssignee{"be": {ID: "u1", Name: "Alice"}}
	cfg.SplitProjectRules = map[string]string{"p1": "rule-1"}
	cfg.Repos = []domain.RepoEntry{{Name: "starhelm", Path: "/repo/starhelm", IsGit: true}}
	cfg.StationOverrides = map[domain.StationID]domain.StationOverride{
		domain.StationClaude: {StationID: domain.StationClaude, DefaultModel: "sonnet", Enabled: true},
	}
	cfg.CustomAgents = []domain.CustomAgentConfig{{
		ID:           "ca1",
		Name:         "Custom1",
		Protocol:     "openai",
		BaseURL:      "https://api.example.com",
		Model:        "gpt-x",
		Temperature:  &temp,
		EnabledTools: []string{"read", "write"},
		MCPServerIDs: []string{"mcp1"},
		Enabled:      true,
	}}
	cfg.MCPServers = []domain.MCPServerConfig{{
		ID:        "mcp1",
		Name:      "FastMCP",
		Transport: "stdio",
		Command:   "node",
		Args:      []string{"server.js"},
		Env:       map[string]string{"KEY": "VAL"},
		Headers:   map[string]string{"X-Token": "abc"},
		Enabled:   true,
	}}
	ff := domain.FeaturesForRole(domain.RoleDev)
	cfg.Features = &ff
	cr := domain.DefaultCodeReviewConfig()
	cr.RepoRules["r1"] = "strict"
	cfg.CodeReview = &cr
	cc := domain.DefaultConnectConfig()
	cfg.Connect = &cc
	sc := domain.DefaultSyncConfig()
	cfg.Sync = &sc
	dw := domain.NormalizeDesktopWidgetConfig(nil)
	cfg.DesktopWidget = &dw

	if err := st.SaveSettings(ctx, cfg); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}

	got1, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings #1: %v", err)
	}
	// Aggressively mutate EVERY reference field on got1.
	got1.DidaIncludeLists[0] = "MUTATED"
	got1.DidaPriorities[0] = 999
	got1.SplitRoles[0].Label = "MUTATED"
	got1.SplitMemberProfiles[0].Roles[0] = "MUTATED"
	got1.SplitRoleAssignees["be"] = domain.SplitRoleAssignee{ID: "x", Name: "MUTATED"}
	got1.SplitProjectRules["p1"] = "MUTATED"
	got1.Repos[0].Name = "MUTATED"
	got1.StationOverrides[domain.StationClaude] = domain.StationOverride{DefaultModel: "MUTATED"}
	*got1.CustomAgents[0].Temperature = 9.99
	got1.CustomAgents[0].EnabledTools[0] = "MUTATED"
	got1.CustomAgents[0].MCPServerIDs[0] = "MUTATED"
	got1.MCPServers[0].Args[0] = "MUTATED"
	got1.MCPServers[0].Env["KEY"] = "MUTATED"
	got1.MCPServers[0].Headers["X-Token"] = "MUTATED"
	got1.Features.CloudAIStation = false
	got1.CodeReview.ProtectedBranches[0] = "MUTATED"
	got1.CodeReview.RepoRules["r1"] = "MUTATED"
	got1.Connect.Enabled = true
	got1.Sync.Enabled = true
	got1.DesktopWidget.Enabled = true

	// Second load must be 100% isolated from mutations to got1.
	got2, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatalf("LoadSettings #2: %v", err)
	}
	if got2.DidaIncludeLists[0] != "inbox" {
		t.Fatalf("DidaIncludeLists leaked mutation: %v", got2.DidaIncludeLists)
	}
	if got2.DidaPriorities[0] != 1 {
		t.Fatalf("DidaPriorities leaked mutation: %v", got2.DidaPriorities)
	}
	if got2.SplitRoles[0].Label != "Backend" {
		t.Fatalf("SplitRoles leaked mutation: %+v", got2.SplitRoles)
	}
	if got2.SplitMemberProfiles[0].Roles[0] != "be" {
		t.Fatalf("SplitMemberProfiles.Roles leaked mutation: %+v", got2.SplitMemberProfiles)
	}
	if got2.SplitRoleAssignees["be"].Name != "Alice" {
		t.Fatalf("SplitRoleAssignees leaked mutation: %+v", got2.SplitRoleAssignees)
	}
	if got2.SplitProjectRules["p1"] != "rule-1" {
		t.Fatalf("SplitProjectRules leaked mutation: %+v", got2.SplitProjectRules)
	}
	if got2.Repos[0].Name != "starhelm" {
		t.Fatalf("Repos leaked mutation: %+v", got2.Repos)
	}
	if got2.StationOverrides[domain.StationClaude].DefaultModel != "sonnet" {
		t.Fatalf("StationOverrides leaked mutation: %+v", got2.StationOverrides)
	}
	if got2.CustomAgents[0].Temperature == nil || *got2.CustomAgents[0].Temperature != 0.42 {
		t.Fatalf("CustomAgents.Temperature leaked mutation: %v", got2.CustomAgents[0].Temperature)
	}
	if got2.CustomAgents[0].EnabledTools[0] != "read" || got2.CustomAgents[0].MCPServerIDs[0] != "mcp1" {
		t.Fatalf("CustomAgents slices leaked mutation: %+v", got2.CustomAgents[0])
	}
	if got2.MCPServers[0].Args[0] != "server.js" || got2.MCPServers[0].Env["KEY"] != "VAL" || got2.MCPServers[0].Headers["X-Token"] != "abc" {
		t.Fatalf("MCPServers leaked mutation: %+v", got2.MCPServers[0])
	}
	if !got2.Features.CloudAIStation {
		t.Fatalf("Features leaked mutation")
	}
	if got2.CodeReview.ProtectedBranches[0] == "MUTATED" || got2.CodeReview.RepoRules["r1"] != "strict" {
		t.Fatalf("CodeReview leaked mutation: %+v", got2.CodeReview)
	}
	if got2.Connect.Enabled || got2.Sync.Enabled || got2.DesktopWidget.Enabled {
		t.Fatalf("pointer struct leaked mutation: connect=%v sync=%v widget=%v", got2.Connect.Enabled, got2.Sync.Enabled, got2.DesktopWidget.Enabled)
	}
}

func TestJsonEqualScalarFastPath(t *testing.T) {
	t1 := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	t1Copy := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Second)
	var nilTime *time.Time

	cases := []struct {
		name string
		a, b any
		want bool
	}{
		{"nil_nil", nil, nil, true},
		{"nil_nonnil", nil, "x", false},
		{"string_eq", "hello", "hello", true},
		{"string_ne", "hello", "world", false},
		{"bool_eq", true, true, true},
		{"bool_ne", true, false, false},
		{"int_eq", 42, 42, true},
		{"int_ne", 42, 43, false},
		{"int64_eq", int64(99), int64(99), true},
		{"float64_eq", 3.14, 3.14, true},
		{"source_eq", domain.SourceYunxiao, domain.SourceYunxiao, true},
		{"source_ne", domain.SourceYunxiao, domain.SourceDida, false},
		{"status_eq", domain.StatusRunning, domain.StatusRunning, true},
		{"status_ne", domain.StatusRunning, domain.StatusDone, false},
		{"wb_eq", domain.WritebackPending, domain.WritebackPending, true},
		{"wb_ne", domain.WritebackPending, domain.WritebackSucceeded, false},
		{"time_nil_nil", nilTime, nilTime, true},
		{"time_nil_val", nilTime, &t1, false},
		{"time_eq_val", &t1, &t1Copy, true},
		{"time_ne_val", &t1, &t2, false},
		{"slice_fallback_eq", []string{"a", "b"}, []string{"a", "b"}, true},
		{"slice_fallback_ne", []string{"a", "b"}, []string{"a", "c"}, false},
	}
	for _, tc := range cases {
		if got := jsonEqual(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: jsonEqual(%v, %v) = %v, want %v", tc.name, tc.a, tc.b, got, tc.want)
		}
	}
}

func TestExportBaselineOpsBatchResolvedCheckpoints(t *testing.T) {
	ctx := context.Background()
	st := openPerfTestStore(t)

	now := time.Now().UTC()
	for i := 1; i <= 3; i++ {
		tid := fmt.Sprintf("tsk_rcp_%d", i)
		sk := fmt.Sprintf("local:%s", tid)
		if err := st.SaveTask(ctx, domain.Task{
			ID:         tid,
			Source:     domain.SourceLocal,
			ExternalID: tid,
			SyncKey:    sk,
			Title:      fmt.Sprintf("Task %d", i),
			Status:     domain.StatusDone,
			CreatedAt:  now,
			UpdatedAt:  now,
		}); err != nil {
			t.Fatalf("SaveTask %s: %v", tid, err)
		}
		// Insert two resolved checkpoints at different times; ExportBaselineOps must pick the latest one!
		older := now.Add(-2 * time.Hour)
		newer := now.Add(-1 * time.Hour)
		cpOld := domain.Checkpoint{ID: fmt.Sprintf("cp_old_%d", i), TaskID: tid, RunID: "r1", Prompt: "old", Resolution: "old_res", CreatedAt: older, ResolvedAt: &older}
		cpNew := domain.Checkpoint{ID: fmt.Sprintf("cp_new_%d", i), TaskID: tid, RunID: "r1", Prompt: "new", Resolution: fmt.Sprintf("res_%d", i), CreatedAt: newer, ResolvedAt: &newer}
		for _, cp := range []domain.Checkpoint{cpOld, cpNew} {
			b, _ := json.Marshal(cp)
			if _, err := st.db.ExecContext(ctx,
				`INSERT INTO task_checkpoints(id, task_id, run_id, payload_json, resolved, created_at) VALUES(?, ?, ?, ?, 1, ?)`,
				cp.ID, tid, cp.RunID, string(b), cp.CreatedAt.Format(time.RFC3339Nano)); err != nil {
				t.Fatalf("insert checkpoint: %v", err)
			}
		}
		hlc := FormatHistoricalHLC(newer, uint16(i), "host1")
		if _, err := st.db.ExecContext(ctx,
			`INSERT INTO sync_field_clocks(entity_type, entity_key, field, hlc) VALUES('task', ?, 'active_checkpoint', ?)`,
			sk, hlc); err != nil {
			t.Fatalf("insert field clock: %v", err)
		}
	}

	ops, err := st.ExportBaselineOps(ctx, "host1", 30)
	if err != nil {
		t.Fatalf("ExportBaselineOps: %v", err)
	}
	found := make(map[string]checkpointSyncPayload)
	for _, op := range ops {
		if op.EntityType == "task" && op.Field == "active_checkpoint" {
			var p checkpointSyncPayload
			if err := json.Unmarshal([]byte(op.ValueJSON), &p); err != nil {
				t.Fatalf("unmarshal active_checkpoint payload: %v", err)
			}
			found[op.EntityKey] = p
		}
	}
	if len(found) != 3 {
		t.Fatalf("expected 3 resolved active_checkpoint ops, got %d", len(found))
	}
	for i := 1; i <= 3; i++ {
		sk := fmt.Sprintf("local:tsk_rcp_%d", i)
		p, ok := found[sk]
		if !ok || !p.Resolved || p.Checkpoint == nil {
			t.Fatalf("missing resolved checkpoint payload for %s: %+v", sk, p)
		}
		wantID := fmt.Sprintf("cp_new_%d", i)
		if p.Checkpoint.ID != wantID || p.Resolution != fmt.Sprintf("res_%d", i) {
			t.Fatalf("for %s got cp=%s res=%q, want cp=%s", sk, p.Checkpoint.ID, p.Resolution, wantID)
		}
	}
}

func TestTargetedQueriesAndIndexes(t *testing.T) {
	ctx := context.Background()
	st := openPerfTestStore(t)

	// Verify required schema indexes exist.
	for _, idxName := range []string{"idx_tasks_list_order", "idx_tasks_status_upd"} {
		var name string
		if err := st.rdb().QueryRowContext(ctx, `SELECT name FROM sqlite_master WHERE type='index' AND name=?`, idxName).Scan(&name); err != nil {
			t.Fatalf("expected index %s to exist: %v", idxName, err)
		}
	}

	// Initially no queued tasks.
	hasQ, err := st.HasQueuedTasks(ctx)
	if err != nil || hasQ {
		t.Fatalf("expected HasQueuedTasks=false on empty DB, got %v err=%v", hasQ, err)
	}

	now := time.Now().UTC()
	seed := []struct {
		id         string
		source     domain.SourceKind
		status     domain.TaskStatus
		queueOrder int
		updatedAt  time.Time
	}{
		{"t_run", domain.SourceYunxiao, domain.StatusRunning, 1, now.Add(-1 * time.Minute)},
		{"t_queue", domain.SourceLocal, domain.StatusQueued, 2, now.Add(-2 * time.Minute)},
		{"t_inbox", domain.SourceYunxiao, domain.StatusInbox, 3, now.Add(-3 * time.Minute)},
		{"t_review", domain.SourceDida, domain.StatusReview, 4, now.Add(-4 * time.Minute)},
		{"t_done_new", domain.SourceYunxiao, domain.StatusDone, 5, now.Add(-5 * time.Minute)},
		{"t_done_mid", domain.SourceLocal, domain.StatusDone, 6, now.Add(-24 * time.Hour)},
		{"t_done_old", domain.SourceLocal, domain.StatusDone, 7, now.Add(-30 * 24 * time.Hour)},
		{"t_fail_old", domain.SourceDida, domain.StatusFailed, 8, now.Add(-25 * 24 * time.Hour)},
		{"t_cancel_new", domain.SourceLocal, domain.StatusCancelled, 9, now.Add(-10 * time.Minute)},
		{"t_arch", domain.SourceYunxiao, domain.StatusArchived, 10, now.Add(-40 * 24 * time.Hour)},
	}
	for _, item := range seed {
		tk := domain.Task{
			ID:         item.id,
			Source:     item.source,
			ExternalID: item.id,
			Title:      "Title " + item.id,
			Status:     item.status,
			QueueOrder: item.queueOrder,
			CreatedAt:  item.updatedAt,
			UpdatedAt:  item.updatedAt,
		}
		if err := st.SaveTask(ctx, tk); err != nil {
			t.Fatalf("SaveTask %s: %v", item.id, err)
		}
		// Set exact historical updated_at column & payload for deterministic cutoff/limit testing.
		if _, err := st.UpdateTaskQuiet(ctx, item.id, func(cur *domain.Task) (bool, error) {
			cur.UpdatedAt = item.updatedAt.UTC()
			return true, nil
		}); err != nil {
			t.Fatalf("update updated_at %s: %v", item.id, err)
		}
		// Attach step, attachment, screen to every task so we can assert selective hydration!
		if _, err := st.AppendStep(ctx, domain.StepEvent{TaskID: item.id, RunID: "r1", Kind: "log", Title: "step-" + item.id}); err != nil {
			t.Fatalf("AppendStep %s: %v", item.id, err)
		}
		if err := st.SaveAttachment(ctx, domain.Attachment{ID: "att_" + item.id, TaskID: item.id, Name: "f.txt", SizeBytes: 10}); err != nil {
			t.Fatalf("SaveAttachment %s: %v", item.id, err)
		}
		if err := st.SaveTaskScreen(ctx, item.id, "screen-"+item.id); err != nil {
			t.Fatalf("SaveTaskScreen %s: %v", item.id, err)
		}
	}
	if err := st.SaveCheckpoint(ctx, domain.Checkpoint{ID: "cp_run", TaskID: "t_run", RunID: "r1", Prompt: "approve?"}); err != nil {
		t.Fatalf("SaveCheckpoint: %v", err)
	}

	// 1. HasQueuedTasks
	hasQ, err = st.HasQueuedTasks(ctx)
	if err != nil || !hasQ {
		t.Fatalf("expected HasQueuedTasks=true, got %v err=%v", hasQ, err)
	}

	// 2. ListTasksByStatuses
	bySt, err := st.ListTasksByStatuses(ctx, domain.StatusRunning, domain.StatusReview)
	if err != nil {
		t.Fatalf("ListTasksByStatuses: %v", err)
	}
	if len(bySt) != 2 || bySt[0].ID != "t_run" || bySt[1].ID != "t_review" {
		t.Fatalf("unexpected ListTasksByStatuses: %+v", bySt)
	}

	// 3. ListOpenTasksBySource
	openYX, err := st.ListOpenTasksBySource(ctx, domain.SourceYunxiao)
	if err != nil {
		t.Fatalf("ListOpenTasksBySource: %v", err)
	}
	if len(openYX) != 2 || openYX[0].ID != "t_run" || openYX[1].ID != "t_inbox" {
		t.Fatalf("unexpected ListOpenTasksBySource(yunxiao): %+v", openYX)
	}

	// 4. ListStaleTerminalTasks (cutoff = 14 days ago -> t_done_old and t_fail_old only!)
	stale, err := st.ListStaleTerminalTasks(ctx, now.Add(-14*24*time.Hour))
	if err != nil {
		t.Fatalf("ListStaleTerminalTasks: %v", err)
	}
	if len(stale) != 2 || stale[0].ID != "t_done_old" || stale[1].ID != "t_fail_old" {
		t.Fatalf("unexpected ListStaleTerminalTasks: %+v", stale)
	}

	// 5. ListTasksForWidget(doneLimit=1 -> 5 non-terminal/non-archived/non-cancelled + top 1 newest done = t_done_new)
	// Non-terminal/non-archived/non-cancelled: t_run, t_queue, t_inbox, t_review, t_fail_old (5 tasks) + t_done_new (1) = 6
	widgetTasks, err := st.ListTasksForWidget(ctx, 1)
	if err != nil {
		t.Fatalf("ListTasksForWidget: %v", err)
	}
	if len(widgetTasks) != 6 {
		t.Fatalf("expected 6 widget tasks, got %d", len(widgetTasks))
	}
	widgetIDs := make(map[string]bool, len(widgetTasks))
	for _, wt := range widgetTasks {
		widgetIDs[wt.ID] = true
	}
	if !widgetIDs["t_done_new"] || widgetIDs["t_done_mid"] || widgetIDs["t_done_old"] || widgetIDs["t_arch"] || widgetIDs["t_cancel_new"] {
		t.Fatalf("unexpected widget task set: %v", widgetIDs)
	}

	// 6. ListTasksForMobile (all non-archived = 9 tasks, hydrated ONLY with attachments & unresolved checkpoints; NO steps, NO screens!)
	mobTasks, err := st.ListTasksForMobile(ctx)
	if err != nil {
		t.Fatalf("ListTasksForMobile: %v", err)
	}
	if len(mobTasks) != 9 {
		t.Fatalf("expected 9 non-archived mobile tasks, got %d", len(mobTasks))
	}
	for _, mt := range mobTasks {
		if mt.Status == domain.StatusArchived {
			t.Fatalf("ListTasksForMobile must exclude archived task %s", mt.ID)
		}
		if len(mt.Steps) != 0 {
			t.Fatalf("ListTasksForMobile must NOT hydrate steps for %s", mt.ID)
		}
		if mt.LiveScreen != "" {
			t.Fatalf("ListTasksForMobile must NOT hydrate screen for %s", mt.ID)
		}
		if len(mt.Attachments) != 1 {
			t.Fatalf("ListTasksForMobile must hydrate attachments for %s, got %d", mt.ID, len(mt.Attachments))
		}
		if mt.ID == "t_run" && (mt.ActiveCheckpoint == nil || mt.ActiveCheckpoint.ID != "cp_run") {
			t.Fatalf("ListTasksForMobile missing unresolved checkpoint on t_run")
		}
	}

	// 7. ListTasksForSnapshot(focusedTaskID="t_done_old")
	// Active statuses: t_run, t_queue, t_review + focused: t_done_old -> hydrated (steps, attachments, screens).
	// Historical non-focused: t_inbox, t_done_new, t_done_mid, t_fail_old, t_cancel_new, t_arch -> NOT hydrated!
	snapTasks, err := st.ListTasksForSnapshot(ctx, "t_done_old")
	if err != nil {
		t.Fatalf("ListTasksForSnapshot: %v", err)
	}
	if len(snapTasks) != len(seed) {
		t.Fatalf("expected %d snapshot tasks, got %d", len(seed), len(snapTasks))
	}
	wantHydrated := map[string]bool{"t_run": true, "t_queue": true, "t_review": true, "t_done_old": true}
	wantAttOnly := map[string]bool{"t_inbox": true}
	for _, stTask := range snapTasks {
		if wantHydrated[stTask.ID] {
			if len(stTask.Steps) != 1 || len(stTask.Attachments) != 1 || stTask.LiveScreen == "" {
				t.Fatalf("expected task %s to be hydrated in snapshot, got steps=%d atts=%d screen=%q",
					stTask.ID, len(stTask.Steps), len(stTask.Attachments), stTask.LiveScreen)
			}
		} else if wantAttOnly[stTask.ID] {
			if len(stTask.Steps) != 0 || len(stTask.Attachments) != 1 || stTask.LiveScreen != "" {
				t.Fatalf("expected open inbox task %s to hydrate attachments only, got steps=%d atts=%d screen=%q",
					stTask.ID, len(stTask.Steps), len(stTask.Attachments), stTask.LiveScreen)
			}
		} else {
			if len(stTask.Steps) != 0 || len(stTask.Attachments) != 0 || stTask.LiveScreen != "" {
				t.Fatalf("expected non-active non-focused task %s to skip hydration, got steps=%d atts=%d screen=%q",
					stTask.ID, len(stTask.Steps), len(stTask.Attachments), stTask.LiveScreen)
			}
		}
	}

	// 8. ResolveChatSessionIDBySyncKey
	chatSess := domain.ChatSession{
		ID:      "chat_local_1",
		SyncKey: "chat:sk_alpha",
		Title:   "Alpha Chat",
	}
	if err := st.SaveChatSession(ctx, chatSess); err != nil {
		t.Fatalf("SaveChatSession: %v", err)
	}
	gotChatID, err := st.ResolveChatSessionIDBySyncKey(ctx, "chat:sk_alpha")
	if err != nil || gotChatID != "chat_local_1" {
		t.Fatalf("ResolveChatSessionIDBySyncKey got (%q, %v), want (chat_local_1, nil)", gotChatID, err)
	}
	missChatID, err := st.ResolveChatSessionIDBySyncKey(ctx, "chat:missing")
	if err != nil || missChatID != "" {
		t.Fatalf("ResolveChatSessionIDBySyncKey missing got (%q, %v), want ('', nil)", missChatID, err)
	}

	// 9. ResolveAutomationIDBySyncKey
	autoRule := domain.AutomationRule{
		ID:      "auto_local_1",
		SyncKey: "auto:sk_beta",
		Name:    "Daily Sync",
		Enabled: true,
	}
	if err := st.SaveAutomation(ctx, autoRule); err != nil {
		t.Fatalf("SaveAutomation: %v", err)
	}
	gotAutoID, err := st.ResolveAutomationIDBySyncKey(ctx, "auto:sk_beta")
	if err != nil || gotAutoID != "auto_local_1" {
		t.Fatalf("ResolveAutomationIDBySyncKey got (%q, %v), want (auto_local_1, nil)", gotAutoID, err)
	}
	missAutoID, err := st.ResolveAutomationIDBySyncKey(ctx, "auto:missing")
	if err != nil || missAutoID != "" {
		t.Fatalf("ResolveAutomationIDBySyncKey missing got (%q, %v), want ('', nil)", missAutoID, err)
	}
}

// =========================================================================
// Go Benchmarks
// =========================================================================

func BenchmarkLoadSettingsCached(b *testing.B) {
	ctx := context.Background()
	st := openPerfTestStore(b)

	cfg := domain.DefaultSettings()
	cfg.ThemeID = "carbon-slate"
	cfg.Repos = []domain.RepoEntry{
		{Name: "repo-a", Path: "/work/repo-a", IsGit: true},
		{Name: "repo-b", Path: "/work/repo-b", IsGit: true},
	}
	ff := domain.FeaturesForRole(domain.RoleDev)
	cfg.Features = &ff
	cr := domain.DefaultCodeReviewConfig()
	cfg.CodeReview = &cr
	cc := domain.DefaultConnectConfig()
	cfg.Connect = &cc
	sc := domain.DefaultSyncConfig()
	cfg.Sync = &sc
	dw := domain.NormalizeDesktopWidgetConfig(nil)
	cfg.DesktopWidget = &dw
	if err := st.SaveSettings(ctx, cfg); err != nil {
		b.Fatalf("SaveSettings: %v", err)
	}
	// Warm cache.
	if _, err := st.LoadSettings(ctx); err != nil {
		b.Fatalf("LoadSettings warmup: %v", err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s, err := st.LoadSettings(ctx)
		if err != nil || s.ThemeID == "" {
			b.Fatalf("LoadSettings failed: %v", err)
		}
	}
}

func BenchmarkJsonEqualScalar(b *testing.B) {
	now := time.Now().UTC()
	nowCopy := now
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if !jsonEqual("StarHelm sync payload title", "StarHelm sync payload title") ||
			!jsonEqual(true, true) ||
			!jsonEqual(42, 42) ||
			!jsonEqual(domain.SourceYunxiao, domain.SourceYunxiao) ||
			!jsonEqual(domain.StatusRunning, domain.StatusRunning) ||
			!jsonEqual(domain.WritebackPending, domain.WritebackPending) ||
			!jsonEqual(&now, &nowCopy) {
			b.Fatal("unexpected inequality")
		}
	}
}

func BenchmarkApplyRemoteSyncOpsBatch500(b *testing.B) {
	ctx := context.Background()
	st := openPerfTestStore(b)
	baseTime := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	b.ReportAllocs()
	b.ResetTimer()
	for iter := 0; iter < b.N; iter++ {
		b.StopTimer()
		ops := make([]domain.SyncOp, 0, 500)
		ts := baseTime.Add(time.Duration(iter+1) * time.Second)
		var seq uint16
		for tIdx := 0; tIdx < 100; tIdx++ {
			sk := fmt.Sprintf("local:bench_t_%03d", tIdx)
			fields := [5][2]string{
				{"title", fmt.Sprintf(`"Bench Task %d iter %d"`, tIdx, iter)},
				{"description", fmt.Sprintf(`"Updated desc %d"`, iter)},
				{"priority", fmt.Sprintf(`%d`, (tIdx+iter)%5)},
				{"pinned", "false"},
				{"latest_progress", fmt.Sprintf(`"step %d"`, iter)},
			}
			for _, f := range fields {
				seq++
				hlc := FormatHistoricalHLC(ts, seq, "peerA")
				ops = append(ops, domain.SyncOp{
					OpID:       fmt.Sprintf("op_%d_%d", iter, seq),
					HLC:        hlc,
					HostID:     "peerA",
					EntityType: "task",
					EntityKey:  sk,
					Field:      f[0],
					OpKind:     "set",
					ValueJSON:  f[1],
					CreatedAt:  ts,
				})
			}
		}
		b.StartTimer()

		summary, err := st.ApplyRemoteSyncOpsBatchDetailed(ctx, ops)
		if err != nil || summary.Applied != 500 {
			b.Fatalf("ApplyRemoteSyncOpsBatchDetailed iter=%d: applied=%d err=%v", iter, summary.Applied, err)
		}
	}
}

func BenchmarkListTasksByStatusesVsLight(b *testing.B) {
	ctx := context.Background()
	st := openPerfTestStore(b)
	now := time.Now().UTC()
	longDesc := strings.Repeat("Detailed task context and acceptance criteria for benchmark payload sizing. ", 12)

	for i := 0; i < 400; i++ {
		status := domain.StatusDone
		if i < 3 {
			status = domain.StatusRunning
		} else if i >= 200 {
			status = domain.StatusArchived
		}
		tid := fmt.Sprintf("tsk_bench_%03d", i)
		if err := st.SaveTask(ctx, domain.Task{
			ID:          tid,
			Source:      domain.SourceYunxiao,
			ExternalID:  fmt.Sprintf("YX-%04d", i),
			Title:       fmt.Sprintf("Benchmark Task #%03d", i),
			Description: longDesc,
			Status:      status,
			QueueOrder:  i,
			Tags:        []string{"backend", "perf", "v2"},
			CreatedAt:   now.Add(-time.Duration(i) * time.Minute),
			UpdatedAt:   now.Add(-time.Duration(i) * time.Minute),
		}); err != nil {
			b.Fatalf("SaveTask %d: %v", i, err)
		}
		// Seed steps & screens on historical tasks too so Snapshot vs ListTasks difference is measurable.
		for s := 0; s < 10; s++ {
			if _, err := st.AppendStep(ctx, domain.StepEvent{
				TaskID: tid,
				RunID:  "run_1",
				Kind:   "log",
				Title:  fmt.Sprintf("Step %d for %s", s, tid),
				Raw:    "command output snippet",
			}); err != nil {
				b.Fatalf("AppendStep: %v", err)
			}
		}
		if err := st.SaveTaskScreen(ctx, tid, "terminal screen snapshot for "+tid); err != nil {
			b.Fatalf("SaveTaskScreen: %v", err)
		}
	}

	b.Run("ListTasksByStatuses_3RunningOf400", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			got, err := st.ListTasksByStatuses(ctx, domain.StatusRunning)
			if err != nil || len(got) != 3 {
				b.Fatalf("ListTasksByStatuses: len=%d err=%v", len(got), err)
			}
		}
	})

	b.Run("ListTasksLight_All400", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			got, err := st.ListTasksLight(ctx)
			if err != nil || len(got) != 400 {
				b.Fatalf("ListTasksLight: len=%d err=%v", len(got), err)
			}
		}
	})

	b.Run("ListTasksForSnapshot_3RunningPlus1FocusedOf400", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			got, err := st.ListTasksForSnapshot(ctx, "tsk_bench_050")
			if err != nil || len(got) != 400 {
				b.Fatalf("ListTasksForSnapshot: len=%d err=%v", len(got), err)
			}
		}
	})

	b.Run("ListTasks_Full400", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			got, err := st.ListTasks(ctx)
			if err != nil || len(got) != 400 {
				b.Fatalf("ListTasks: len=%d err=%v", len(got), err)
			}
		}
	})

	b.Run("GetTaskMeta_Cached", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			got, err := st.GetTaskMeta(ctx, "tsk_bench_050")
			if err != nil || got == nil {
				b.Fatalf("GetTaskMeta: %v", err)
			}
		}
	})

	b.Run("FindByExternalID_Cached", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			got, err := st.FindByExternalID(ctx, domain.SourceYunxiao, "YX-0050")
			if err != nil || got == nil {
				b.Fatalf("FindByExternalID: %v", err)
			}
		}
	})

	b.Run("ResolveTaskIDBySyncKey_Cached", func(b *testing.B) {
		meta, _ := st.GetTaskMeta(ctx, "tsk_bench_050")
		sk := meta.SyncKey
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			id, err := st.ResolveTaskIDBySyncKey(ctx, sk)
			if err != nil || id != "tsk_bench_050" {
				b.Fatalf("ResolveTaskIDBySyncKey: id=%q err=%v", id, err)
			}
		}
	})

	b.Run("HasAnyTask_Cached", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			ok, err := st.HasAnyTask(ctx)
			if err != nil || !ok {
				b.Fatalf("HasAnyTask: ok=%v err=%v", ok, err)
			}
		}
	})
}

func BenchmarkMetadataCaches(b *testing.B) {
	ctx := context.Background()
	st := openPerfTestStore(b)
	for i := 0; i < 20; i++ {
		_ = st.UpsertCodeReview(ctx, domain.CodeReviewItem{
			ID: fmt.Sprintf("cr_%02d", i), RepoID: "repo1", RepoName: "Repo1", LocalID: fmt.Sprintf("%d", i+1),
			Title: fmt.Sprintf("MR #%d", i+1), Status: domain.CRStatusPassed,
		})
		_ = st.SaveAutomation(ctx, domain.AutomationRule{
			ID: fmt.Sprintf("auto_%02d", i), Name: fmt.Sprintf("Auto %d", i), Enabled: true,
		})
		_ = st.SaveChatSession(ctx, domain.ChatSession{
			ID: fmt.Sprintf("chat_%02d", i), Title: fmt.Sprintf("Chat %d", i),
		})
		_ = st.UpsertPairedMobileDevice(ctx, domain.PairedMobileDevice{
			ID: fmt.Sprintf("dev_%02d", i), DevicePubKey: fmt.Sprintf("pk_%02d", i), Fingerprint: fmt.Sprintf("fp_%02d", i), Name: fmt.Sprintf("Phone %d", i),
		})
	}
	// Warm all caches
	_, _ = st.ListCodeReviews(ctx, 200)
	_, _ = st.ListAutomations(ctx)
	_, _ = st.ListChatSessions(ctx)
	_, _ = st.ListPairedMobileDevices(ctx)

	b.Run("ListCodeReviews_20", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			got, err := st.ListCodeReviews(ctx, 200)
			if err != nil || len(got) != 20 {
				b.Fatalf("ListCodeReviews: len=%d err=%v", len(got), err)
			}
		}
	})
	b.Run("CountCodeReviewStats", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			total, _, _, _, _, _, err := st.CountCodeReviewStats(ctx)
			if err != nil || total != 20 {
				b.Fatalf("CountCodeReviewStats: total=%d err=%v", total, err)
			}
		}
	})
	b.Run("ListAutomations_20", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			got, err := st.ListAutomations(ctx)
			if err != nil || len(got) != 20 {
				b.Fatalf("ListAutomations: len=%d err=%v", len(got), err)
			}
		}
	})
	b.Run("ListChatSessions_20", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			got, err := st.ListChatSessions(ctx)
			if err != nil || len(got) != 20 {
				b.Fatalf("ListChatSessions: len=%d err=%v", len(got), err)
			}
		}
	})
	b.Run("ListPairedMobileDevices_20", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			got, err := st.ListPairedMobileDevices(ctx)
			if err != nil || len(got) != 20 {
				b.Fatalf("ListPairedMobileDevices: len=%d err=%v", len(got), err)
			}
		}
	})
}
