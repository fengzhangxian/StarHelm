package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestDidaAdapterFetchOpenParsesModifiedTime(t *testing.T) {
	projectsList := []map[string]any{
		{"id": "6687proj", "name": "工作"},
	}
	tasksPayload := []map[string]any{
		{
			"id":           "6b2_plus08",
			"projectId":    "6687proj",
			"title":        "评估GPT-6 Luna",
			"content":      "测试内容",
			"status":       0,
			"dueDate":      "2026-12-18T23:59:00.000+0800",
			"createdTime":  "2026-12-17T10:00:00.000+0800",
			"modifiedTime": "2026-12-18T22:21:00.000+0800",
		},
		{
			"id":           "6b2_utc_z",
			"projectId":    "6687proj",
			"title":        "UTC Z 任务",
			"content":      "测试内容2",
			"status":       0,
			"createdTime":  "2026-12-17T08:00:00Z",
			"modifiedTime": "2026-12-18T14:21:30.000Z",
		},
		{
			"id":          "6b2_fallback_created",
			"projectId":   "6687proj",
			"title":       "无 modifiedTime 回退 createdTime",
			"content":     "测试内容3",
			"status":      0,
			"createdTime": "2026-12-18T14:21:00+0000",
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		if method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"protocolVersion": "2024-11-05"},
			})
			return
		}
		if method == "tools/call" {
			params, _ := rpc["params"].(map[string]any)
			name, _ := params["name"].(string)
			var text string
			switch name {
			case "list_projects":
				b, _ := json.Marshal(projectsList)
				text = string(b)
			case "filter_tasks":
				b, _ := json.Marshal(tasksPayload)
				text = string(b)
			default:
				text = "{}"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": text}}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{}})
	}))
	defer srv.Close()

	adapter := &DidaAdapter{nowFn: func() time.Time { return time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC) }}
	cfg := domain.DefaultSettings()
	cfg.DidaEndpoint = srv.URL
	cfg.DidaTimeRange = "all"

	res, err := adapter.FetchOpen(context.Background(), cfg)
	if err != nil {
		t.Fatalf("FetchOpen failed: %v", err)
	}
	if len(res.Tasks) != 3 {
		t.Fatalf("expected 3 tasks, got %d", len(res.Tasks))
	}

	byID := map[string]domain.Task{}
	for _, tk := range res.Tasks {
		byID[tk.ExternalID] = tk
	}

	wantPlus08 := time.Date(2026, 12, 18, 14, 21, 0, 0, time.UTC)
	if got := byID["6b2_plus08"].UpdatedAt; !got.Equal(wantPlus08) {
		t.Fatalf("6b2_plus08 UpdatedAt = %v, want %v", got, wantPlus08)
	}
	wantZ := time.Date(2026, 12, 18, 14, 21, 30, 0, time.UTC)
	if got := byID["6b2_utc_z"].UpdatedAt; !got.Equal(wantZ) {
		t.Fatalf("6b2_utc_z UpdatedAt = %v, want %v", got, wantZ)
	}
	if got := byID["6b2_fallback_created"].UpdatedAt; !got.Equal(wantPlus08) {
		t.Fatalf("6b2_fallback_created UpdatedAt = %v, want %v", got, wantPlus08)
	}
}

func TestUpsertIncomingDoesNotRevertNewerDueAtTitleOrReopenStaleDida(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	syncer := NewSyncer(st)
	syncedAt := time.Date(2026, 12, 20, 5, 13, 0, 0, time.UTC)
	closedAt := time.Date(2026, 12, 20, 5, 13, 0, 0, time.UTC)

	doneTask := domain.Task{
		ID:              "tsk_dida_done",
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "6b2a11111111111111111111",
		SourceProjectID: "6687proj",
		SourceStatus:    "已完成",
		SourceStatusID:  "completed",
		Title:           "评估GPT-6 Luna...",
		Description:     "本地最新描述",
		StartAt:         "2026-12-20 09:00",
		DueAt:           "2026-12-20 23:59",
		Status:          domain.StatusDone,
		WritebackStatus: domain.WritebackSucceeded,
		CompletedAt:     &closedAt,
		LastSyncedAt:    &syncedAt,
	}
	doneTask.SyncKey = store.ComputeTaskSyncKey(doneTask)
	if err := st.SaveTask(ctx, doneTask); err != nil {
		t.Fatalf("save doneTask: %v", err)
	}

	hlc0513 := store.FormatHistoricalHLC(closedAt, 0, "host-a")
	if err := st.AppendSyncOps(ctx, []domain.SyncOp{
		{OpID: "op1", HLC: hlc0513, HostID: "host-a", EntityType: "task", EntityKey: doneTask.SyncKey, Field: "title", OpKind: "set", ValueJSON: `"评估GPT-6 Luna..."`},
		{OpID: "op2", HLC: hlc0513, HostID: "host-a", EntityType: "task", EntityKey: doneTask.SyncKey, Field: "due_at", OpKind: "set", ValueJSON: `"2026-12-20 23:59"`},
		{OpID: "op3", HLC: hlc0513, HostID: "host-a", EntityType: "task", EntityKey: doneTask.SyncKey, Field: "description", OpKind: "set", ValueJSON: `"本地最新描述"`},
		{OpID: "op4", HLC: hlc0513, HostID: "host-a", EntityType: "task", EntityKey: doneTask.SyncKey, Field: "lifecycle_bundle", OpKind: "set", ValueJSON: `{}`},
	}); err != nil {
		t.Fatalf("append sync ops: %v", err)
	}

	staleRemoteMod := time.Date(2026, 12, 18, 14, 21, 0, 0, time.UTC)
	incomingStale := domain.Task{
		Source:          domain.SourceDingTalkDida,
		ExternalID:      doneTask.ExternalID,
		SourceProjectID: doneTask.SourceProjectID,
		SourceStatus:    "未完成",
		SourceStatusID:  "undone",
		Title:           "评估是否切换 gpt-6-luna...",
		Description:     "旧的滴答描述",
		StartAt:         "12-18 09:00",
		DueAt:           "12-18 23:59",
		Status:          domain.StatusInbox,
		UpdatedAt:       staleRemoteMod,
	}

	if _, _, _, err := syncer.upsertIncomingDetailed(ctx, incomingStale); err != nil {
		t.Fatalf("upsertIncomingDetailed: %v", err)
	}
	got, err := st.GetTask(ctx, doneTask.ID)
	if err != nil || got == nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.Status != domain.StatusDone {
		t.Fatalf("expected Status to stay done, got %s (msg=%q)", got.Status, got.SourceUpdateMsg)
	}
	if got.SourceStatus != "已完成" || got.SourceStatusID != "completed" {
		t.Fatalf("expected SourceStatus to stay 已完成/completed, got %q/%q", got.SourceStatus, got.SourceStatusID)
	}
	if got.DueAt != "2026-12-20 23:59" {
		t.Fatalf("expected DueAt to stay 2026-12-20 23:59, got %q", got.DueAt)
	}
	if got.StartAt != "2026-12-20 09:00" {
		t.Fatalf("expected StartAt to stay 2026-12-20 09:00, got %q", got.StartAt)
	}
	if got.Title != "评估GPT-6 Luna..." {
		t.Fatalf("expected Title to stay 评估GPT-6 Luna..., got %q", got.Title)
	}
	if got.Description != "本地最新描述" {
		t.Fatalf("expected Description to stay 本地最新描述, got %q", got.Description)
	}
	for _, ev := range got.SourceEvents {
		if ev.Kind == "reopened" {
			t.Fatalf("expected NO reopened event, got %+v", ev)
		}
	}

	// Active/open task with newer local field clocks must also keep its newer title/due_at
	// without raising false "来源有更新" banners.
	activeTask := domain.Task{
		ID:              "tsk_dida_active",
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "6b2a22222222222222222222",
		SourceProjectID: "6687proj",
		SourceStatus:    "未完成",
		SourceStatusID:  "undone",
		Title:           "延期后的新标题",
		Description:     "新描述",
		StartAt:         "2026-12-20 09:00",
		DueAt:           "2026-12-20 23:59",
		Status:          domain.StatusRunning,
		LastSyncedAt:    &syncedAt,
	}
	activeTask.SyncKey = store.ComputeTaskSyncKey(activeTask)
	if err := st.SaveTask(ctx, activeTask); err != nil {
		t.Fatalf("save activeTask: %v", err)
	}
	if err := st.AppendSyncOps(ctx, []domain.SyncOp{
		{OpID: "op5", HLC: hlc0513, HostID: "host-a", EntityType: "task", EntityKey: activeTask.SyncKey, Field: "title", OpKind: "set", ValueJSON: `"延期后的新标题"`},
		{OpID: "op6", HLC: hlc0513, HostID: "host-a", EntityType: "task", EntityKey: activeTask.SyncKey, Field: "due_at", OpKind: "set", ValueJSON: `"2026-12-20 23:59"`},
		{OpID: "op7", HLC: hlc0513, HostID: "host-a", EntityType: "task", EntityKey: activeTask.SyncKey, Field: "description", OpKind: "set", ValueJSON: `"新描述"`},
	}); err != nil {
		t.Fatalf("append active sync ops: %v", err)
	}

	incomingActiveStale := domain.Task{
		Source:          domain.SourceDingTalkDida,
		ExternalID:      activeTask.ExternalID,
		SourceProjectID: activeTask.SourceProjectID,
		SourceStatus:    "未完成",
		SourceStatusID:  "undone",
		Title:           "旧标题",
		Description:     "旧描述",
		StartAt:         "12-18 09:00",
		DueAt:           "12-18 23:59",
		Status:          domain.StatusInbox,
		UpdatedAt:       staleRemoteMod,
	}
	if _, _, _, err := syncer.upsertIncomingDetailed(ctx, incomingActiveStale); err != nil {
		t.Fatalf("upsertIncomingDetailed active: %v", err)
	}
	gotActive, err := st.GetTask(ctx, activeTask.ID)
	if err != nil || gotActive == nil {
		t.Fatalf("GetTask active: %v", err)
	}
	if gotActive.Title != "延期后的新标题" || gotActive.DueAt != "2026-12-20 23:59" || gotActive.StartAt != "2026-12-20 09:00" {
		t.Fatalf("stale Dida poll overwrote active task: title=%q due=%q start=%q", gotActive.Title, gotActive.DueAt, gotActive.StartAt)
	}
	if gotActive.SourceChanged || gotActive.SourceUpdateMsg != "" {
		t.Fatalf("expected no false source-changed banner for skipped stale fields, got changed=%v msg=%q", gotActive.SourceChanged, gotActive.SourceUpdateMsg)
	}
}

func TestUpsertIncomingAllowsGenuineNewerDidaReopenAndEdit(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	syncer := NewSyncer(st)
	closedAt := time.Date(2026, 12, 20, 5, 13, 0, 0, time.UTC)

	doneTask := domain.Task{
		ID:              "tsk_dida_reopen",
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "6b2a33333333333333333333",
		SourceProjectID: "6687proj",
		SourceStatus:    "已完成",
		SourceStatusID:  "completed",
		Title:           "评估GPT-6 Luna...",
		Description:     "原描述",
		DueAt:           "2026-12-20 23:59",
		Status:          domain.StatusDone,
		WritebackStatus: domain.WritebackSucceeded,
		CompletedAt:     &closedAt,
		LastSyncedAt:    &closedAt,
	}
	doneTask.SyncKey = store.ComputeTaskSyncKey(doneTask)
	if err := st.SaveTask(ctx, doneTask); err != nil {
		t.Fatalf("save doneTask: %v", err)
	}

	hlc0513 := store.FormatHistoricalHLC(closedAt, 0, "host-a")
	if err := st.AppendSyncOps(ctx, []domain.SyncOp{
		{OpID: "op1", HLC: hlc0513, HostID: "host-a", EntityType: "task", EntityKey: doneTask.SyncKey, Field: "title", OpKind: "set", ValueJSON: `"评估GPT-6 Luna..."`},
		{OpID: "op2", HLC: hlc0513, HostID: "host-a", EntityType: "task", EntityKey: doneTask.SyncKey, Field: "due_at", OpKind: "set", ValueJSON: `"2026-12-20 23:59"`},
		{OpID: "op3", HLC: hlc0513, HostID: "host-a", EntityType: "task", EntityKey: doneTask.SyncKey, Field: "description", OpKind: "set", ValueJSON: `"原描述"`},
		{OpID: "op4", HLC: hlc0513, HostID: "host-a", EntityType: "task", EntityKey: doneTask.SyncKey, Field: "lifecycle_bundle", OpKind: "set", ValueJSON: `{}`},
	}); err != nil {
		t.Fatalf("append sync ops: %v", err)
	}

	// Genuine newer modification on Dida365 at 06:00Z (strictly after 05:13Z + 5s).
	newerRemoteMod := time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	incomingNewer := domain.Task{
		Source:          domain.SourceDingTalkDida,
		ExternalID:      doneTask.ExternalID,
		SourceProjectID: doneTask.SourceProjectID,
		SourceStatus:    "未完成",
		SourceStatusID:  "undone",
		Title:           "评估GPT-6 Luna（远端补充）",
		Description:     "远端补充描述",
		DueAt:           "12-22 18:00",
		Status:          domain.StatusInbox,
		UpdatedAt:       newerRemoteMod,
	}

	if _, _, _, err := syncer.upsertIncomingDetailed(ctx, incomingNewer); err != nil {
		t.Fatalf("upsertIncomingDetailed: %v", err)
	}
	got, err := st.GetTask(ctx, doneTask.ID)
	if err != nil || got == nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.Status != domain.StatusInbox {
		t.Fatalf("expected genuine newer Dida reopen to StatusInbox, got %s", got.Status)
	}
	if got.DueAt != "12-22 18:00" {
		t.Fatalf("expected newer Dida DueAt 12-22 18:00, got %q", got.DueAt)
	}
	if got.Title != "评估GPT-6 Luna（远端补充）" {
		t.Fatalf("expected newer Dida Title, got %q", got.Title)
	}
	if got.Description != "远端补充描述" {
		t.Fatalf("expected newer Dida Description, got %q", got.Description)
	}
	if got.SourceStatus != "未完成" {
		t.Fatalf("expected SourceStatus 未完成, got %q", got.SourceStatus)
	}
	foundReopen := false
	for _, ev := range got.SourceEvents {
		if ev.Kind == "reopened" {
			foundReopen = true
			break
		}
	}
	if !foundReopen {
		t.Fatalf("expected reopened source event, got %+v", got.SourceEvents)
	}
}

func TestWillSyncRemoteTaskAndFalseWritebackGuard(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	realSyncer := NewSyncer(st, &DidaAdapter{}, &YunxiaoAdapter{})
	mockSyncer := NewSyncer(st, &fakeAdapter{id: "dida365"}, &fakeAdapter{id: "yunxiao"})

	legacyDingTalkDida := domain.Task{
		ID:              "tsk_legacy",
		Source:          domain.SourceDingTalkDida,
		ExternalID:      "6b2legacy",
		SourceProjectID: "6687proj",
	}
	pureNativeDingTalk := domain.Task{
		ID:         "tsk_native",
		Source:     domain.SourceDingTalkDida,
		ExternalID: "dingtalk:msg123",
	}
	localTask := domain.Task{
		ID:     "tsk_local",
		Source: domain.SourceLocal,
	}
	yunxiaoTask := domain.Task{
		ID:         "tsk_yx",
		Source:     domain.SourceYunxiao,
		ExternalID: "YX-100",
	}

	cfgDidaOff := domain.DefaultSettings()
	cfgDidaOff.Features = &domain.FeatureFlags{Dida365: false, YunxiaoSource: true}

	cfgDidaOn := domain.DefaultSettings()
	cfgDidaOn.Features = &domain.FeatureFlags{Dida365: true, YunxiaoSource: true}

	cfgNilFeatures := domain.AppSettings{}

	if realSyncer.WillSyncRemoteTask(cfgDidaOff, legacyDingTalkDida) {
		t.Fatalf("realSyncer: expected false for SourceDingTalkDida when Dida365=false")
	}
	if realSyncer.WillSyncRemoteTask(cfgNilFeatures, legacyDingTalkDida) {
		t.Fatalf("realSyncer: expected false for SourceDingTalkDida when Features=nil (default Dida365=false)")
	}
	if mockSyncer.WillSyncRemoteTask(cfgDidaOff, legacyDingTalkDida) {
		t.Fatalf("mockSyncer: expected false for SourceDingTalkDida when explicit Features.Dida365=false")
	}
	if !mockSyncer.WillSyncRemoteTask(cfgNilFeatures, legacyDingTalkDida) {
		t.Fatalf("mockSyncer: expected true for unit-test compat when Features=nil and no real *DidaAdapter")
	}
	if !realSyncer.WillSyncRemoteTask(cfgDidaOn, legacyDingTalkDida) {
		t.Fatalf("realSyncer: expected true for SourceDingTalkDida when Dida365=true")
	}
	if !mockSyncer.WillSyncRemoteTask(cfgDidaOn, legacyDingTalkDida) {
		t.Fatalf("mockSyncer: expected true for SourceDingTalkDida when Dida365=true")
	}
	if realSyncer.WillSyncRemoteTask(cfgDidaOn, pureNativeDingTalk) {
		t.Fatalf("expected false for pure native DingTalk task even when Dida365=true")
	}
	if realSyncer.WillSyncRemoteTask(cfgDidaOn, localTask) {
		t.Fatalf("expected false for local task")
	}
	if !realSyncer.WillSyncRemoteTask(cfgDidaOff, yunxiaoTask) {
		t.Fatalf("expected true for Yunxiao task when Dida365=false")
	}
}

func TestYunxiaoSyncPreservesLocalDueAtPriorityAndBlocksStaleOverwrite(t *testing.T) {
	// 1. Verify YunxiaoAdapter.FetchOpen parses gmtModified (epoch ms), updateTime (RFC3339),
	// and falls back to gmtCreate into emitted domain.Task.UpdatedAt.
	modMsTime := time.Date(2026, 12, 18, 14, 21, 0, 0, time.UTC)
	isoModTime := time.Date(2026, 12, 19, 8, 30, 0, 0, time.UTC)
	createFallbackTime := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

	projectsList := []map[string]any{
		{"id": "proj-yx-1", "name": "赢他IoT"},
	}
	workitemsPayload := []map[string]any{
		{
			"id":           "wi_epoch_ms",
			"serialNumber": "IOT-101",
			"subject":      "修复设备重连状态",
			"status":       map[string]any{"id": "100010", "name": "处理中"},
			"gmtCreate":    createFallbackTime.UnixMilli(),
			"gmtModified":  modMsTime.UnixMilli(),
		},
		{
			"id":           "wi_iso_update",
			"serialNumber": "IOT-102",
			"subject":      "补齐心跳超时日志",
			"status":       map[string]any{"id": "100010", "name": "待处理"},
			"updateTime":   "2026-12-19T16:30:00+08:00",
		},
		{
			"id":           "wi_fallback_create",
			"serialNumber": "IOT-103",
			"subject":      "仅带 gmtCreate 的工作项",
			"status":       map[string]any{"id": "100010", "name": "待处理"},
			"gmtCreate":    createFallbackTime.UnixMilli(),
		},
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		if method == "initialize" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"protocolVersion": "2024-11-05"},
			})
			return
		}
		if method == "tools/call" {
			params, _ := rpc["params"].(map[string]any)
			name, _ := params["name"].(string)
			var text string
			switch strings.TrimPrefix(name, "yunxiao__") {
			case "search_projects":
				b, _ := json.Marshal(projectsList)
				text = string(b)
			case "search_workitems":
				b, _ := json.Marshal(workitemsPayload)
				text = string(b)
			default:
				text = "{}"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result":  map[string]any{"content": []map[string]any{{"type": "text", "text": text}}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{}})
	}))
	defer srv.Close()

	yx := &YunxiaoAdapter{}
	cfg := domain.DefaultSettings()
	cfg.YunxiaoEndpoint = srv.URL
	cfg.YunxiaoOrgID = "org-1"
	cfg.YunxiaoTimeRange = "all"

	res, err := yx.FetchOpen(context.Background(), cfg)
	if err != nil {
		t.Fatalf("Yunxiao FetchOpen failed: %v", err)
	}
	if len(res.Tasks) != 3 {
		t.Fatalf("expected 3 Yunxiao tasks, got %d", len(res.Tasks))
	}
	byID := map[string]domain.Task{}
	for _, tk := range res.Tasks {
		byID[tk.ExternalID] = tk
	}
	if got := byID["wi_epoch_ms"].UpdatedAt; !got.Equal(modMsTime) {
		t.Fatalf("wi_epoch_ms UpdatedAt = %v, want %v", got, modMsTime)
	}
	if got := byID["wi_iso_update"].UpdatedAt; !got.Equal(isoModTime) {
		t.Fatalf("wi_iso_update UpdatedAt = %v, want %v", got, isoModTime)
	}
	if got := byID["wi_fallback_create"].UpdatedAt; !got.Equal(createFallbackTime) {
		t.Fatalf("wi_fallback_create UpdatedAt = %v, want %v", got, createFallbackTime)
	}

	// 2. Verify upsertIncomingDetailed preserves local DueAt/StartAt/Priority on Yunxiao blank sync,
	// blocks stale field overwrites and stale reopens, and protects Dida Priority/Progress/Tags.
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	syncer := NewSyncer(st)

	localEditAt := time.Date(2026, 12, 20, 5, 13, 0, 0, time.UTC)
	staleMod := time.Date(2026, 12, 18, 14, 21, 0, 0, time.UTC)
	newerMod := time.Date(2026, 12, 20, 6, 30, 0, 0, time.UTC)
	hlcLocal := store.FormatHistoricalHLC(localEditAt, 0, "host-a")

	// 2a. Active Yunxiao task: blank remote DueAt/StartAt/Priority must NEVER wipe local values, even on newer sync!
	yxActive := domain.Task{
		ID:              "tsk_yx_active",
		Source:          domain.SourceYunxiao,
		SourceOrgID:     "org-1",
		ExternalID:      "wi_active_1",
		SourceProjectID: "proj-yx-1",
		SourceStatus:    "处理中",
		SourceStatusID:  "100010",
		SourceAssignee:  "张三",
		Title:           "本地修改后的云效标题",
		Description:     "本地最新描述",
		StartAt:         "2026-12-20 09:00",
		DueAt:           "2026-12-21 18:00",
		Priority:        5,
		Status:          domain.StatusRunning,
		LastSyncedAt:    &localEditAt,
	}
	yxActive.SyncKey = store.ComputeTaskSyncKey(yxActive)
	if err := st.SaveTask(ctx, yxActive); err != nil {
		t.Fatalf("save yxActive: %v", err)
	}
	if err := st.AppendSyncOps(ctx, []domain.SyncOp{
		{OpID: "yx_op1", HLC: hlcLocal, HostID: "host-a", EntityType: "task", EntityKey: yxActive.SyncKey, Field: "title", OpKind: "set", ValueJSON: `"本地修改后的云效标题"`},
		{OpID: "yx_op2", HLC: hlcLocal, HostID: "host-a", EntityType: "task", EntityKey: yxActive.SyncKey, Field: "description", OpKind: "set", ValueJSON: `"本地最新描述"`},
		{OpID: "yx_op3", HLC: hlcLocal, HostID: "host-a", EntityType: "task", EntityKey: yxActive.SyncKey, Field: "source_status", OpKind: "set", ValueJSON: `"处理中"`},
		{OpID: "yx_op4", HLC: hlcLocal, HostID: "host-a", EntityType: "task", EntityKey: yxActive.SyncKey, Field: "source_assignee", OpKind: "set", ValueJSON: `"张三"`},
	}); err != nil {
		t.Fatalf("append yx active ops: %v", err)
	}

	// Stale Yunxiao poll -> must NOT revert title/description/status/assignee AND must keep DueAt/StartAt/Priority.
	if _, _, _, err := syncer.upsertIncomingDetailed(ctx, domain.Task{
		Source:          domain.SourceYunxiao,
		SourceOrgID:     "org-1",
		ExternalID:      "wi_active_1",
		SourceProjectID: "proj-yx-1",
		SourceStatus:    "待处理",
		SourceStatusID:  "100005",
		SourceAssignee:  "旧处理人",
		Title:           "旧云效标题",
		Description:     "旧云效描述",
		DueAt:           "",
		StartAt:         "",
		Priority:        0,
		Status:          domain.StatusInbox,
		UpdatedAt:       staleMod,
	}); err != nil {
		t.Fatalf("upsert stale yxActive: %v", err)
	}
	gotActive, _ := st.GetTask(ctx, yxActive.ID)
	if gotActive.Title != "本地修改后的云效标题" || gotActive.Description != "本地最新描述" ||
		gotActive.SourceStatus != "处理中" || gotActive.SourceAssignee != "张三" ||
		gotActive.DueAt != "2026-12-21 18:00" || gotActive.StartAt != "2026-12-20 09:00" || gotActive.Priority != 5 {
		t.Fatalf("stale Yunxiao sync corrupted active task: %+v", gotActive)
	}
	if gotActive.SourceChanged || gotActive.SourceUpdateMsg != "" {
		t.Fatalf("expected no false banner for stale/blank Yunxiao sync, got changed=%v msg=%q", gotActive.SourceChanged, gotActive.SourceUpdateMsg)
	}

	// Even a genuinely newer Yunxiao poll with blank DueAt/StartAt/Priority must STILL preserve local values!
	if _, _, _, err := syncer.upsertIncomingDetailed(ctx, domain.Task{
		Source:          domain.SourceYunxiao,
		SourceOrgID:     "org-1",
		ExternalID:      "wi_active_1",
		SourceProjectID: "proj-yx-1",
		SourceStatus:    "开发中",
		SourceStatusID:  "100012",
		SourceAssignee:  "李四",
		Title:           "远端新标题",
		Description:     "远端新描述",
		DueAt:           "",
		StartAt:         "",
		Priority:        0,
		Status:          domain.StatusInbox,
		UpdatedAt:       newerMod,
	}); err != nil {
		t.Fatalf("upsert newer yxActive: %v", err)
	}
	gotNewer, _ := st.GetTask(ctx, yxActive.ID)
	if gotNewer.Title != "远端新标题" || gotNewer.SourceStatus != "开发中" || gotNewer.SourceAssignee != "李四" {
		t.Fatalf("expected newer Yunxiao fields to apply, got title=%q status=%q assignee=%q", gotNewer.Title, gotNewer.SourceStatus, gotNewer.SourceAssignee)
	}
	if gotNewer.DueAt != "2026-12-21 18:00" || gotNewer.StartAt != "2026-12-20 09:00" || gotNewer.Priority != 5 {
		t.Fatalf("blank Yunxiao fields wiped local DueAt/StartAt/Priority: due=%q start=%q prio=%d", gotNewer.DueAt, gotNewer.StartAt, gotNewer.Priority)
	}
	if strings.Contains(gotNewer.SourceUpdateMsg, "截止时间已清除") {
		t.Fatalf("unexpected false due-cleared banner on Yunxiao sync: %q", gotNewer.SourceUpdateMsg)
	}

	// 2b. Closed Yunxiao task must NEVER be clobbered or reopened by a stale poll (UpdatedAt <= closedAt+5s),
	// while a genuine newer reopen (UpdatedAt > closedAt+5s) still reopens to StatusInbox.
	yxDone := domain.Task{
		ID:              "tsk_yx_done",
		Source:          domain.SourceYunxiao,
		SourceOrgID:     "org-1",
		ExternalID:      "wi_done_1",
		SourceProjectID: "proj-yx-1",
		SourceStatus:    "已修复",
		SourceStatusID:  "29",
		Title:           "已修复的缺陷",
		Description:     "修复说明",
		DueAt:           "2026-12-20 18:00",
		Priority:        3,
		Status:          domain.StatusDone,
		WritebackStatus: domain.WritebackSucceeded,
		CompletedAt:     &localEditAt,
		LastSyncedAt:    &localEditAt,
	}
	yxDone.SyncKey = store.ComputeTaskSyncKey(yxDone)
	if err := st.SaveTask(ctx, yxDone); err != nil {
		t.Fatalf("save yxDone: %v", err)
	}

	if _, _, _, err := syncer.upsertIncomingDetailed(ctx, domain.Task{
		Source:          domain.SourceYunxiao,
		SourceOrgID:     "org-1",
		ExternalID:      "wi_done_1",
		SourceProjectID: "proj-yx-1",
		SourceStatus:    "再次打开",
		SourceStatusID:  "30",
		Title:           "旧快照标题",
		Description:     "旧快照描述",
		Status:          domain.StatusInbox,
		UpdatedAt:       staleMod,
	}); err != nil {
		t.Fatalf("upsert stale yxDone: %v", err)
	}
	gotDone, _ := st.GetTask(ctx, yxDone.ID)
	if gotDone.Status != domain.StatusDone || gotDone.SourceStatus != "已修复" || gotDone.Title != "已修复的缺陷" || gotDone.DueAt != "2026-12-20 18:00" || gotDone.Priority != 3 {
		t.Fatalf("stale Yunxiao poll clobbered or reopened done task: %+v", gotDone)
	}

	// Genuine newer Yunxiao reopen strictly after closedAt+5s -> must reopen to StatusInbox!
	if _, _, _, err := syncer.upsertIncomingDetailed(ctx, domain.Task{
		Source:          domain.SourceYunxiao,
		SourceOrgID:     "org-1",
		ExternalID:      "wi_done_1",
		SourceProjectID: "proj-yx-1",
		SourceStatus:    "再次打开",
		SourceStatusID:  "30",
		Title:           "QA 复测未通过",
		Description:     "复测步骤",
		Status:          domain.StatusInbox,
		UpdatedAt:       newerMod,
	}); err != nil {
		t.Fatalf("upsert newer reopen yxDone: %v", err)
	}
	gotReopened, _ := st.GetTask(ctx, yxDone.ID)
	if gotReopened.Status != domain.StatusInbox || gotReopened.SourceStatus != "再次打开" {
		t.Fatalf("expected genuine newer Yunxiao reopen to StatusInbox, got status=%s srcStatus=%q", gotReopened.Status, gotReopened.SourceStatus)
	}

	// 2c. Dida365 stale poll must also respect newer local Priority, Progress, and Tags clocks.
	didaTask := domain.Task{
		ID:              "tsk_dida_fields",
		Source:          domain.SourceDida,
		ExternalID:      "dida_ext_fields",
		SourceProjectID: "6687proj",
		SourceStatus:    "未完成",
		SourceStatusID:  "undone",
		Title:           "滴答字段保护",
		Priority:        5,
		Progress:        80,
		Tags:            []string{"urgent", "p0"},
		Status:          domain.StatusInbox,
		LastSyncedAt:    &localEditAt,
	}
	didaTask.SyncKey = store.ComputeTaskSyncKey(didaTask)
	if err := st.SaveTask(ctx, didaTask); err != nil {
		t.Fatalf("save didaTask: %v", err)
	}
	if err := st.AppendSyncOps(ctx, []domain.SyncOp{
		{OpID: "d_op1", HLC: hlcLocal, HostID: "host-a", EntityType: "task", EntityKey: didaTask.SyncKey, Field: "priority", OpKind: "set", ValueJSON: `5`},
		{OpID: "d_op2", HLC: hlcLocal, HostID: "host-a", EntityType: "task", EntityKey: didaTask.SyncKey, Field: "progress", OpKind: "set", ValueJSON: `80`},
		{OpID: "d_op3", HLC: hlcLocal, HostID: "host-a", EntityType: "task", EntityKey: didaTask.SyncKey, Field: "tags:item:urgent", OpKind: "add", ValueJSON: `"urgent"`},
	}); err != nil {
		t.Fatalf("append dida ops: %v", err)
	}
	if _, _, _, err := syncer.upsertIncomingDetailed(ctx, domain.Task{
		Source:          domain.SourceDida,
		ExternalID:      "dida_ext_fields",
		SourceProjectID: "6687proj",
		SourceStatus:    "未完成",
		SourceStatusID:  "undone",
		Title:           "滴答字段保护",
		Priority:        1,
		Progress:        20,
		Tags:            []string{"old-tag"},
		Status:          domain.StatusInbox,
		UpdatedAt:       staleMod,
	}); err != nil {
		t.Fatalf("upsert stale didaTask: %v", err)
	}
	gotDida, _ := st.GetTask(ctx, didaTask.ID)
	if gotDida.Priority != 5 || gotDida.Progress != 80 || len(gotDida.Tags) != 2 || gotDida.Tags[0] != "urgent" {
		t.Fatalf("stale Dida poll overwrote newer Priority/Progress/Tags: prio=%d prog=%d tags=%v", gotDida.Priority, gotDida.Progress, gotDida.Tags)
	}
}

func TestFormatShortDueNeverPersistsRelativeToday(t *testing.T) {
	now := time.Now().Local()
	todayYMD := now.Format("2006-01-02")

	// Today timed ISO -> explicit YYYY-MM-DD HH:MM (never "今日 18:30")
	todayTimed := time.Date(now.Year(), now.Month(), now.Day(), 18, 30, 0, 0, now.Location()).Format(time.RFC3339)
	if got := formatShortDue(todayTimed); got != todayYMD+" 18:30" {
		t.Fatalf("formatShortDue(today timed) = %q, want %q", got, todayYMD+" 18:30")
	}

	// Today 23:59 ISO -> explicit YYYY-MM-DD 23:59 (never "今日 23:59")
	today2359 := time.Date(now.Year(), now.Month(), now.Day(), 23, 59, 0, 0, now.Location()).Format(time.RFC3339)
	if got := formatShortDue(today2359); got != todayYMD+" 23:59" {
		t.Fatalf("formatShortDue(today 23:59) = %q, want %q", got, todayYMD+" 23:59")
	}

	// Today all-day (00:00) ISO -> explicit YYYY-MM-DD (never "今日")
	todayAllDay := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).Format(time.RFC3339)
	if got := formatShortDue(todayAllDay); got != todayYMD {
		t.Fatalf("formatShortDue(today all-day) = %q, want %q", got, todayYMD)
	}

	// Same-year non-today & next-year -> always explicit YYYY-MM-DD (unambiguous across year-end)
	nextYear := now.Year() + 1
	if got := formatShortDue(fmt.Sprintf("%d-01-18T00:00:00+0800", nextYear)); got != fmt.Sprintf("%d-01-18", nextYear) {
		t.Fatalf("formatShortDue(next year) = %q, want %d-01-18", got, nextYear)
	}
	if got := formatShortDue(fmt.Sprintf("%d-01-18T14:15:00+0800", now.Year())); got != fmt.Sprintf("%d-01-18 14:15", now.Year()) {
		t.Fatalf("formatShortDue(same year timed) = %q, want %d-01-18 14:15", got, now.Year())
	}

	// NormalizeDingTalkDueAt must also resolve relative "今日 HH:MM" / "明日 HH:MM" to explicit dates
	ref := time.Date(2026, 12, 18, 10, 0, 0, 0, time.Local)
	if got := NormalizeDingTalkDueAt("今日", ref); got != "2026-12-18 23:59" {
		t.Fatalf("NormalizeDingTalkDueAt(今日) = %q, want 2026-12-18 23:59", got)
	}
	if got := NormalizeDingTalkDueAt("今日 18:00", ref); got != "2026-12-18 18:00" {
		t.Fatalf("NormalizeDingTalkDueAt(今日 18:00) = %q, want 2026-12-18 18:00", got)
	}
	if got := NormalizeDingTalkDueAt("明日 09:30", ref); got != "2026-12-19 09:30" {
		t.Fatalf("NormalizeDingTalkDueAt(明日 09:30) = %q, want 2026-12-19 09:30", got)
	}
}

func TestRemoteStateFilteredDoesNotArchiveRemotePeerTask(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	// Enable distributed sync on this store as host-b (PC with narrower local filter).
	seq := 0
	st.SetSyncRecorder("host-b", func() string {
		seq++
		return fmt.Sprintf("0000000000000600-%04d-host-b", seq)
	})

	now := time.Now().UTC()
	peerInbox := domain.Task{
		ID:              "tsk_peer_inbox",
		Source:          domain.SourceYunxiao,
		SourceOrgID:     "org-1",
		ExternalID:      "wi_peer_filtered",
		SourceProjectID: "proj-wide-only",
		SourceStatus:    "处理中",
		Title:           "PC-A 宽筛选拉取的进行中待办",
		Status:          domain.StatusInbox,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	peerInbox.SyncKey = store.ComputeTaskSyncKey(peerInbox)

	peerCompleted := domain.Task{
		ID:              "tsk_peer_completed",
		Source:          domain.SourceYunxiao,
		SourceOrgID:     "org-1",
		ExternalID:      "wi_peer_done",
		SourceProjectID: "proj-wide-only",
		SourceStatus:    "处理中",
		Title:           "远端确实已完成的任务",
		Status:          domain.StatusInbox,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	peerCompleted.SyncKey = store.ComputeTaskSyncKey(peerCompleted)

	localFiltered := domain.Task{
		ID:              "tsk_local_filtered",
		Source:          domain.SourceYunxiao,
		SourceOrgID:     "org-1",
		ExternalID:      "wi_local_filtered",
		SourceProjectID: "proj-local",
		SourceStatus:    "待验收",
		Title:           "本机自有但被本机收窄筛选排除的任务",
		Status:          domain.StatusInbox,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	localFiltered.SyncKey = store.ComputeTaskSyncKey(localFiltered)

	// Save peer tasks under remote sync origin and record host-a lifecycle_bundle ownership.
	remoteCtx := store.WithWriteOrigin(ctx, store.OriginRemoteSync)
	if err := st.SaveTask(remoteCtx, peerInbox); err != nil {
		t.Fatalf("SaveTask peerInbox: %v", err)
	}
	if err := st.SaveTask(remoteCtx, peerCompleted); err != nil {
		t.Fatalf("SaveTask peerCompleted: %v", err)
	}
	// Save localFiltered under local origin so host-b owns its lifecycle_bundle.
	if err := st.SaveTask(ctx, localFiltered); err != nil {
		t.Fatalf("SaveTask localFiltered: %v", err)
	}

	hlcPeer := store.FormatHistoricalHLC(now, 1, "host-a")
	if err := st.AppendSyncOps(ctx, []domain.SyncOp{
		{OpID: "peer_lb_1", HLC: hlcPeer, HostID: "host-a", EntityType: "task", EntityKey: peerInbox.SyncKey, Field: "lifecycle_bundle", OpKind: "set", ValueJSON: `{"st":"inbox"}`},
		{OpID: "peer_lb_2", HLC: hlcPeer, HostID: "host-a", EntityType: "task", EntityKey: peerCompleted.SyncKey, Field: "lifecycle_bundle", OpKind: "set", ValueJSON: `{"st":"inbox"}`},
	}); err != nil {
		t.Fatalf("AppendSyncOps peer ownership: %v", err)
	}
	if !st.IsFieldOwnedByRemotePeer(ctx, "task", peerInbox.SyncKey, "lifecycle_bundle") {
		t.Fatalf("precondition failed: expected peerInbox lifecycle_bundle owned by remote peer")
	}
	if st.IsFieldOwnedByRemotePeer(ctx, "task", localFiltered.SyncKey, "lifecycle_bundle") {
		t.Fatalf("precondition failed: expected localFiltered lifecycle_bundle owned locally")
	}

	ad := &inspectingFakeAdapter{
		fakeAdapter: fakeAdapter{id: "yunxiao", name: "云效工作项", items: nil},
		inspections: map[string]RemoteTaskInspection{
			"wi_peer_filtered":  {Kind: RemoteStateFiltered, StatusID: "100010", StatusName: "处理中", Reason: "所属项目不在当前同步筛选范围内"},
			"wi_peer_done":      {Kind: RemoteStateCompleted, StatusID: "29", StatusName: "已修复"},
			"wi_local_filtered": {Kind: RemoteStateFiltered, StatusID: "100015", StatusName: "待验收", Reason: "当前同步筛选范围不含「待验收」"},
		},
	}
	syncer := NewSyncer(st, ad)
	syncer.SyncAll(ctx, domain.DefaultSettings())

	gotPeerInbox, _ := st.GetTask(ctx, peerInbox.ID)
	if gotPeerInbox == nil || gotPeerInbox.Status != domain.StatusInbox {
		t.Fatalf("expected peer-owned inbox task to stay StatusInbox under local RemoteStateFiltered, got %+v", gotPeerInbox)
	}
	if len(gotPeerInbox.SourceEvents) != 0 || gotPeerInbox.SourceUpdateMsg != "" {
		t.Fatalf("expected no archive notice/events on skipped peer-owned filtered task, got msg=%q events=%+v", gotPeerInbox.SourceUpdateMsg, gotPeerInbox.SourceEvents)
	}

	gotPeerCompleted, _ := st.GetTask(ctx, peerCompleted.ID)
	if gotPeerCompleted == nil || gotPeerCompleted.Status != domain.StatusArchived {
		t.Fatalf("expected remotely completed peer task to still archive, got %+v", gotPeerCompleted)
	}

	gotLocalFiltered, _ := st.GetTask(ctx, localFiltered.ID)
	if gotLocalFiltered == nil || gotLocalFiltered.Status != domain.StatusArchived {
		t.Fatalf("expected locally-owned filtered task to still archive, got %+v", gotLocalFiltered)
	}

	// Single-PC mode (no SetSyncRecorder): RemoteStateFiltered must still archive normally.
	stSingle, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open single-PC store: %v", err)
	}
	defer stSingle.Close()
	if err := stSingle.SaveTask(ctx, localFiltered); err != nil {
		t.Fatalf("save single-PC task: %v", err)
	}
	singleSyncer := NewSyncer(stSingle, ad)
	singleSyncer.SyncAll(ctx, domain.DefaultSettings())
	gotSingle, _ := stSingle.GetTask(ctx, localFiltered.ID)
	if gotSingle == nil || gotSingle.Status != domain.StatusArchived {
		t.Fatalf("expected single-PC RemoteStateFiltered task to archive, got %+v", gotSingle)
	}
}
