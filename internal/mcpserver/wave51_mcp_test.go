package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"starhelm/internal/domain"
	"starhelm/internal/store"
)

func TestWave51ValidateWakeAddrAndLoadCredentials(t *testing.T) {
	valid := []string{
		"127.0.0.1:1",
		"127.0.0.1:8080",
		"127.0.0.1:65535",
	}
	for _, addr := range valid {
		if !validateWakeAddr(addr) {
			t.Errorf("validateWakeAddr(%q) = false, want true", addr)
		}
	}

	invalid := []string{
		"",
		"127.0.0.1",
		"127.0.0.1:",
		"127.0.0.1:0",
		"127.0.0.1:65536",
		"127.0.0.1:-1",
		"127.0.0.1:+8080",
		"127.0.0.1:08080",
		"127.0.0.1:8080@evil.com",
		"127.0.0.1:8080/evil",
		"127.0.0.1:8080?x=1",
		"127.0.0.1:8080#frag",
		"localhost:8080",
		"[::1]:8080",
		"0.0.0.0:8080",
		"192.168.1.1:8080",
	}
	for _, addr := range invalid {
		if validateWakeAddr(addr) {
			t.Errorf("validateWakeAddr(%q) = true, want false", addr)
		}
	}

	dir := t.TempDir()
	srv := NewServer(dir, nil, nil)
	if err := os.WriteFile(filepath.Join(dir, "wake.token"), []byte("tok-secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "wake.addr"), []byte("127.0.0.1:8080@evil.com\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if addr, tok, ok := srv.loadWakeCredentials(true); ok || addr != "" || tok != "" {
		t.Fatalf("expected authority-injected wake.addr to be rejected, got addr=%q tok=%q ok=%v", addr, tok, ok)
	}

	if err := os.WriteFile(filepath.Join(dir, "wake.addr"), []byte("127.0.0.1:18080\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	addr, tok, ok := srv.loadWakeCredentials(true)
	if !ok || addr != "127.0.0.1:18080" || tok != "tok-secret" {
		t.Fatalf("expected valid wake credentials, got addr=%q tok=%q ok=%v", addr, tok, ok)
	}
}

func TestWave51CreateTaskPrefersInboxUsingStField(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	srv := NewServer(dir, st, func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
		if action != "createLocalTask" {
			return map[string]any{"ok": true}, nil
		}
		return map[string]any{
			"tasks": []any{
				// Real domain.Task JSON uses "st", not "status".
				map[string]any{
					"id":        "t_done_newer",
					"title":     "重名任务",
					"st":        "done",
					"createdAt": "2026-12-21T08:00:00Z",
					"updatedAt": "2026-12-21T08:00:00Z",
				},
				map[string]any{
					"id":        "t_inbox_created",
					"title":     "重名任务",
					"st":        "inbox",
					"createdAt": "2026-12-21T07:00:00Z",
					"updatedAt": "2026-12-21T07:00:00Z",
				},
				map[string]any{
					"id":        "t_inbox_older",
					"title":     "重名任务",
					"st":        "inbox",
					"createdAt": "2026-12-20T07:00:00Z",
					"updatedAt": "2026-12-20T07:00:00Z",
				},
			},
		}, nil
	})

	res, err := srv.callTool(context.Background(), "create_task", json.RawMessage(`{"title":"重名任务"}`))
	if err != nil {
		t.Fatalf("create_task failed: %v", err)
	}
	taskMap, _ := res.(map[string]any)["task"].(map[string]any)
	if taskMap["id"] != "t_inbox_created" {
		t.Fatalf("expected newest inbox task via st field (t_inbox_created), got %+v", taskMap)
	}
}

func TestWave51UpdateTaskFailClosedAndNilStoreBaseline(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	// 1. Store present, task missing -> MUST fail closed with "任务不存在" and NEVER call editTask.
	editCalled := false
	srvWithStore := NewServer(dir, st, func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
		if action == "editTask" {
			editCalled = true
		}
		return map[string]any{"ok": true}, nil
	})
	_, err = srvWithStore.callTool(ctx, "update_task", json.RawMessage(`{"taskId":"nonexistent_id","priority":5}`))
	if err == nil || err.Error() != "任务不存在" {
		t.Fatalf("expected error 任务不存在 for missing task, got %v", err)
	}
	if editCalled {
		t.Fatal("editTask RPC must NOT be called when task does not exist in store")
	}

	// 2. Store nil, RPC snapshot has baseline -> fetches baseline, preserves fields, sets PreserveOmittedBody=true.
	var capturedEdit domain.TaskEditRequest
	editCalled = false
	srvNilStore := NewServer(dir, nil, func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
		switch action {
		case "snapshot":
			return map[string]any{
				"tasks": []any{
					map[string]any{
						"id":             "t_rpc_1",
						"title":          "保留原标题",
						"description":    "保留原正文",
						"extraNotes":     "保留备注",
						"due":            "2026-12-31",
						"priority":       3,
						"tags":           []string{"backend", "p0"},
						"sourceStatusId": "st_1",
						"sourceStatus":   "处理中",
					},
				},
			}, nil
		case "editTask":
			editCalled = true
			if uErr := json.Unmarshal(raw, &capturedEdit); uErr != nil {
				t.Fatalf("unmarshal editTask: %v", uErr)
			}
			return map[string]any{"ok": true}, nil
		default:
			return map[string]any{"ok": true}, nil
		}
	})
	if _, err := srvNilStore.callTool(ctx, "update_task", json.RawMessage(`{"taskId":"t_rpc_1","priority":5}`)); err != nil {
		t.Fatalf("update_task with nil store + snapshot baseline failed: %v", err)
	}
	if !editCalled {
		t.Fatal("expected editTask RPC to be called after fetching baseline")
	}
	if capturedEdit.Title != "保留原标题" ||
		capturedEdit.Description != "保留原正文" ||
		capturedEdit.ExtraNotes != "保留备注" ||
		capturedEdit.Due != "2026-12-31" ||
		capturedEdit.Priority != 5 ||
		len(capturedEdit.Tags) != 2 ||
		capturedEdit.StatusID != "st_1" ||
		!capturedEdit.PreserveOmittedBody {
		t.Fatalf("unexpected merged editTask payload: %+v", capturedEdit)
	}

	// 3. Explicit empty description clears PreserveOmittedBody so caller can intentionally clear body.
	capturedEdit = domain.TaskEditRequest{}
	if _, err := srvNilStore.callTool(ctx, "update_task", json.RawMessage(`{"taskId":"t_rpc_1","description":""}`)); err != nil {
		t.Fatalf("update_task explicit empty description failed: %v", err)
	}
	if capturedEdit.PreserveOmittedBody || capturedEdit.Description != "" || capturedEdit.Title != "保留原标题" {
		t.Fatalf("expected explicit empty description with PreserveOmittedBody=false, got %+v", capturedEdit)
	}

	// 4. Store nil, task absent from snapshot -> fails closed with "任务不存在" and NEVER calls editTask.
	editCalled = false
	_, err = srvNilStore.callTool(ctx, "update_task", json.RawMessage(`{"taskId":"t_rpc_missing","priority":1}`))
	if err == nil || err.Error() != "任务不存在" {
		t.Fatalf("expected 任务不存在 when missing from RPC snapshot, got %v", err)
	}
	if editCalled {
		t.Fatal("editTask RPC must NOT be called when task is missing from RPC snapshot")
	}

	// 5. Store nil and GUI disconnected -> fails closed without calling editTask.
	srvOfflineNilStore := NewServer(dir, nil, nil)
	if _, err := srvOfflineNilStore.callTool(ctx, "update_task", json.RawMessage(`{"taskId":"t_rpc_1","priority":1}`)); err == nil {
		t.Fatal("expected error when store is nil and GUI is disconnected")
	}
}
