package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestMCPServerStdioInitializeAndTools(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var calledAction string
	srv := NewServer(dir, st, func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
		calledAction = action
		if action == "syncSources" {
			return map[string]any{"synced": true}, nil
		}
		return map[string]any{"ok": true, "action": action}, nil
	})

	var in bytes.Buffer
	in.WriteString(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}` + "\n")
	in.WriteString(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n")
	in.WriteString(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}` + "\n")
	in.WriteString(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"sync_sources","arguments":{}}}` + "\n")
	in.WriteString(`{"jsonrpc":"2.0","id":4,"method":"resources/list"}` + "\n")

	var out bytes.Buffer
	if err := srv.ServeStream(context.Background(), &in, &out); err != nil {
		t.Fatalf("ServeStream failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 responses (notification skipped), got %d:\n%s", len(lines), out.String())
	}
	if calledAction != "syncSources" {
		t.Fatalf("expected syncSources RPC proxy, got %q", calledAction)
	}
	if !strings.Contains(lines[1], `"dispatch_tasks"`) || !strings.Contains(lines[1], `"list_automations"`) {
		t.Fatalf("expected tools/list to include dispatch_tasks and list_automations")
	}

	// Verify offline SQLite fallback CRUD when GUI is not running
	offlineSrv := NewServer(dir, st, nil)
	resRaw := offlineSrv.HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"create_task","arguments":{"title":"MCP 创建的测试任务"}}}`))
	b, _ := json.Marshal(resRaw)
	if !strings.Contains(string(b), "MCP 创建的测试任务") {
		t.Fatalf("expected offline create_task to succeed, got %s", string(b))
	}
	listRaw := offlineSrv.HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"list_tasks","arguments":{"status":"inbox"}}}`))
	lb, _ := json.Marshal(listRaw)
	if !strings.Contains(string(lb), "MCP 创建的测试任务") {
		t.Fatalf("expected offline list_tasks to return created task, got %s", string(lb))
	}

	// Verify client config bundle formatting
	cfg := BuildClientConfigs(`D:\StarHelm\StarHelm.exe`, dir, false)
	if !strings.Contains(cfg.JSONConfig, `"starhelm"`) || !strings.Contains(cfg.TOMLConfig, `[mcp_servers.starhelm]`) || !strings.Contains(cfg.CLICommand, `--mcp`) {
		t.Fatalf("unexpected client config bundle: %+v", cfg)
	}

	// Verify partial update_task merges existing task fields instead of wiping them
	tasks, _ := st.ListTasks(context.Background())
	if len(tasks) == 0 {
		t.Fatalf("expected created task in store")
	}
	tid := tasks[0].ID
	var capturedEdit map[string]any
	patchSrv := NewServer(dir, st, func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
		if action == "editTask" {
			_ = json.Unmarshal(raw, &capturedEdit)
			return map[string]any{"ok": true}, nil
		}
		if action == "getTaskScreen" {
			return map[string]any{"taskId": tid, "screen": "LIVE_MEMORY_SCREEN"}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	_ = patchSrv.HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"update_task","arguments":{"taskId":"`+tid+`","priority":5}}}`))
	if capturedEdit["title"] != "MCP 创建的测试任务" || capturedEdit["priority"] != float64(5) {
		t.Fatalf("expected partial update_task to preserve title and update priority=5, got %+v", capturedEdit)
	}
	scrRaw := patchSrv.HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"get_task_screen","arguments":{"taskId":"`+tid+`"}}}`))
	sb, _ := json.Marshal(scrRaw)
	if !strings.Contains(string(sb), "LIVE_MEMORY_SCREEN") {
		t.Fatalf("expected get_task_screen to prefer live RPC memory screen, got %s", string(sb))
	}
}

func TestMCPServerCompleteToolCoverageAndAutomationsCRUD(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	defs := ToolDefinitions()
	if len(defs) < 60 {
		t.Fatalf("expected complete MCP toolset (>=60 tools), got %d", len(defs))
	}

	seen := map[string]bool{}
	var hasSaveAutoSchema bool
	for _, d := range defs {
		if d.Name == "" || d.Description == "" || d.InputSchema == nil {
			t.Fatalf("invalid tool definition: %+v", d)
		}
		if seen[d.Name] {
			t.Fatalf("duplicate MCP tool name: %s", d.Name)
		}
		seen[d.Name] = true
		if d.Name == "save_automation" {
			props, _ := d.InputSchema["properties"].(map[string]any)
			ruleObj, _ := props["rule"].(map[string]any)
			ruleProps, _ := ruleObj["properties"].(map[string]any)
			if ruleProps["trigger"] != nil && ruleProps["callbacks"] != nil && ruleProps["prompt"] != nil {
				hasSaveAutoSchema = true
			}
		}
	}
	if !hasSaveAutoSchema {
		t.Fatal("save_automation must expose full nested trigger/callbacks/prompt JSON schema")
	}

	// Verify EVERY declared tool routes cleanly (never hits "unknown tool") and snapshot bloat is stripped
	var lastAction string
	proxySrv := NewServer(dir, st, func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
		lastAction = action
		return map[string]any{
			"ok":       true,
			"action":   action,
			"snapshot": map[string]any{"tasks": []any{"HUGE_SNAPSHOT_DATA"}},
		}, nil
	})
	for _, d := range defs {
		res, callErr := proxySrv.callTool(context.Background(), d.Name, json.RawMessage(`{"taskId":"t1","id":"r1","query":"q","title":"T","rule":{"name":"R","prompt":"P","trigger":{"kind":"manual"}},"content":"C","commentId":"c1","paths":["a.go"],"text":"hi","filePath":"a.go","line":1,"comment":"fix","feedback":"fb","taskIds":["t1"],"stationId":"cloud_ai","addTaskIds":["t2"],"subtaskId":"s1","items":[{"taskId":"t1","title":"s"}],"rawText":"r","draft":"d","action":"appInfo","callback":{"kind":"notify"}}`))
		if callErr != nil && strings.Contains(callErr.Error(), "unknown tool") {
			t.Fatalf("tool %s is declared in ToolDefinitions but missing handler in callTool!", d.Name)
		}
		b, _ := json.Marshal(res)
		if strings.Contains(string(b), "HUGE_SNAPSHOT_DATA") {
			t.Fatalf("tool %s leaked bloated embedded snapshot payload: %s", d.Name, string(b))
		}
	}
	if lastAction == "" {
		t.Fatal("expected proxy calls to hit backend RPC")
	}

	// Verify offline SQLite full automation CRUD lifecycle (save_automation -> list -> toggle -> delete)
	offlineSrv := NewServer(dir, st, nil)
	saveRes, err := offlineSrv.callTool(context.Background(), "save_automation", json.RawMessage(`{"rule":{"name":"每日巡检","enabled":true,"trigger":{"kind":"daily","timeOfDay":"09:30"},"prompt":"巡检当日高优任务","stationId":"cloud_ai"}}`))
	if err != nil {
		t.Fatalf("offline save_automation failed: %v", err)
	}
	sb, _ := json.Marshal(saveRes)
	var saved struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	}
	_ = json.Unmarshal(sb, &saved)
	if saved.ID == "" || saved.Name != "每日巡检" || !saved.Enabled {
		t.Fatalf("unexpected saved automation: %s", string(sb))
	}

	togRes, err := offlineSrv.callTool(context.Background(), "toggle_automation", json.RawMessage(`{"id":"`+saved.ID+`","enabled":false}`))
	if err != nil {
		t.Fatalf("offline toggle_automation failed: %v", err)
	}
	if tb, _ := json.Marshal(togRes); !strings.Contains(string(tb), `"enabled":false`) {
		t.Fatalf("expected toggled enabled=false, got %s", string(tb))
	}

	if _, err := offlineSrv.callTool(context.Background(), "delete_automation", json.RawMessage(`{"id":"`+saved.ID+`"}`)); err != nil {
		t.Fatalf("offline delete_automation failed: %v", err)
	}
	afterDel, _ := st.ListAutomations(context.Background())
	if len(afterDel) != 0 {
		t.Fatalf("expected 0 automations after delete, got %d", len(afterDel))
	}

	// Verify Release Center MCP tools + starhelm://releases offline SQLite fallback
	now := time.Now().UTC()
	_ = st.SaveTask(context.Background(), domain.Task{
		ID: "rel_mcp_1", Title: "订单超时配置优化", Source: domain.SourceLocal, Status: domain.StatusDone,
		Release: &domain.ReleaseRecord{
			Stage:     domain.ReleaseStagePendingProd,
			Configs:   []string{"order.timeout=30s"},
			StagedAt:  &now,
			UpdatedAt: now,
		},
		CreatedAt: now, UpdatedAt: now,
	})
	relRes, err := offlineSrv.readResource(context.Background(), "starhelm://releases")
	if err != nil {
		t.Fatalf("starhelm://releases failed: %v", err)
	}
	rb, _ := json.Marshal(relRes)
	if !strings.Contains(string(rb), "rel_mcp_1") || !strings.Contains(string(rb), "order.timeout=30s") {
		t.Fatalf("expected starhelm://releases to return staged task, got %s", string(rb))
	}
}

func TestMCPCreateTaskOfflineGuardExternalIDAndOnlineNewestMatch(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	offlineSrv := NewServer(dir, st, nil)

	// 1. Offline remote targetSource must be rejected clearly without writing to SQLite.
	for _, remoteSrc := range []string{"yunxiao", "dida365"} {
		_, err := offlineSrv.callTool(context.Background(), "create_task", json.RawMessage(`{"title":"远端任务","targetSource":"`+remoteSrc+`"}`))
		if err == nil {
			t.Fatalf("expected offline create_task with targetSource=%q to fail", remoteSrc)
		}
		wantMsg := "创建远端来源任务（" + remoteSrc + "）需要星舵桌面端（StarHelm.exe）处于运行状态"
		if err.Error() != wantMsg {
			t.Fatalf("unexpected error for targetSource=%q: got %q, want %q", remoteSrc, err.Error(), wantMsg)
		}
	}
	if existing, _ := st.ListTasks(context.Background()); len(existing) != 0 {
		t.Fatalf("expected 0 tasks persisted after rejected remote offline create_task, got %d", len(existing))
	}

	// 2. Offline local task (including case-insensitive "LOCAL") populates ExternalID == ID, WritebackNone, and Fields.
	res, err := offlineSrv.callTool(context.Background(), "create_task", json.RawMessage(`{"title":"离线本地任务","description":"任务详细说明","targetSource":"LOCAL"}`))
	if err != nil {
		t.Fatalf("offline local create_task failed: %v", err)
	}
	resMap, ok := res.(map[string]any)
	if !ok {
		t.Fatalf("expected map response, got %T", res)
	}
	created, ok := resMap["task"].(domain.Task)
	if !ok {
		t.Fatalf("expected domain.Task in response, got %T", resMap["task"])
	}
	if created.ID == "" || created.ExternalID != created.ID {
		t.Fatalf("expected ExternalID == ID (%q), got %q", created.ID, created.ExternalID)
	}
	if created.WritebackStatus != domain.WritebackNone {
		t.Fatalf("expected WritebackStatus=%q, got %q", domain.WritebackNone, created.WritebackStatus)
	}
	if len(created.Fields) != 1 || created.Fields[0].Key != "说明" || created.Fields[0].Value != "任务详细说明" {
		t.Fatalf("expected Fields with 说明, got %+v", created.Fields)
	}
	persisted, err := st.GetTask(context.Background(), created.ID)
	if err != nil || persisted == nil {
		t.Fatalf("expected persisted task %q, err=%v", created.ID, err)
	}
	if persisted.ExternalID != persisted.ID || persisted.WritebackStatus != domain.WritebackNone {
		t.Fatalf("persisted task metadata mismatch: %+v", persisted)
	}

	// 3. Online duplicate-title selection prefers inbox + newest createdAt/updatedAt, and last match on tie.
	onlineSrv := NewServer(dir, st, func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
		if action != "createLocalTask" {
			return map[string]any{"ok": true}, nil
		}
		var req struct {
			Title string `json:"title"`
		}
		_ = json.Unmarshal(raw, &req)
		if req.Title == "同名重复任务" {
			return map[string]any{
				"tasks": []any{
					map[string]any{"id": "t_done_newest", "title": "同名重复任务", "status": "done", "createdAt": "2026-12-21T05:00:00Z", "updatedAt": "2026-12-21T05:00:00Z"},
					map[string]any{"id": "t_inbox_old", "title": "同名重复任务", "status": "inbox", "createdAt": "2026-12-20T01:00:00Z", "updatedAt": "2026-12-20T01:00:00Z"},
					map[string]any{"id": "t_inbox_newest", "title": "同名重复任务", "status": "inbox", "createdAt": "2026-12-21T02:00:00Z", "updatedAt": "2026-12-21T02:00:00Z"},
					map[string]any{"id": "t_inbox_stale_after", "title": "同名重复任务", "status": "inbox", "createdAt": "2026-12-19T01:00:00Z", "updatedAt": "2026-12-19T01:00:00Z"},
				},
			}, nil
		}
		return map[string]any{
			"tasks": []any{
				map[string]any{"id": "t_tie_first", "title": "同时间戳任务", "status": "inbox", "createdAt": "2026-12-21T02:00:00Z", "updatedAt": "2026-12-21T02:00:00Z"},
				map[string]any{"id": "t_tie_last", "title": "同时间戳任务", "status": "inbox", "createdAt": "2026-12-21T02:00:00Z", "updatedAt": "2026-12-21T02:00:00Z"},
			},
		}, nil
	})

	dupRes, err := onlineSrv.callTool(context.Background(), "create_task", json.RawMessage(`{"title":"同名重复任务"}`))
	if err != nil {
		t.Fatalf("online create_task duplicate title failed: %v", err)
	}
	dupTask, _ := dupRes.(map[string]any)["task"].(map[string]any)
	if dupTask["id"] != "t_inbox_newest" {
		t.Fatalf("expected newest inbox task t_inbox_newest, got %+v", dupTask)
	}

	tieRes, err := onlineSrv.callTool(context.Background(), "create_task", json.RawMessage(`{"title":"同时间戳任务"}`))
	if err != nil {
		t.Fatalf("online create_task tie failed: %v", err)
	}
	tieTask, _ := tieRes.(map[string]any)["task"].(map[string]any)
	if tieTask["id"] != "t_tie_last" {
		t.Fatalf("expected last match t_tie_last on timestamp tie, got %+v", tieTask)
	}
}
