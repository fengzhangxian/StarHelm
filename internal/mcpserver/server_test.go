package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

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
