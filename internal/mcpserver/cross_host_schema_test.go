package mcpserver

import (
	"context"
	"encoding/json"
	"testing"

	"starhelm/internal/store"
)

func TestMCPCrossHostDispatchAndAutomationSchema(t *testing.T) {
	defs := ToolDefinitions()

	var dispatchSchema map[string]any
	var saveAutoSchema map[string]any
	for _, d := range defs {
		switch d.Name {
		case "dispatch_tasks":
			dispatchSchema = d.InputSchema
		case "save_automation":
			saveAutoSchema = d.InputSchema
		}
	}
	if dispatchSchema == nil {
		t.Fatal("dispatch_tasks tool definition not found")
	}
	props, ok := dispatchSchema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("dispatch_tasks schema missing properties: %+v", dispatchSchema)
	}
	for _, field := range []string{"targetHostId", "repoCanonicalId"} {
		prop, exists := props[field].(map[string]any)
		if !exists {
			t.Fatalf("dispatch_tasks schema missing optional property %q", field)
		}
		if prop["type"] != "string" {
			t.Fatalf("expected %q type=string, got %v", field, prop["type"])
		}
	}
	// Ensure targetHostId and repoCanonicalId remain optional (not in required).
	if reqs, ok := dispatchSchema["required"].([]string); ok {
		for _, r := range reqs {
			if r == "targetHostId" || r == "repoCanonicalId" {
				t.Fatalf("expected %q to be optional, found in required: %v", r, reqs)
			}
		}
	}

	// Verify save_automation exposes runOnHostId under rule.properties.
	if saveAutoSchema == nil {
		t.Fatal("save_automation tool definition not found")
	}
	autoProps, _ := saveAutoSchema["properties"].(map[string]any)
	ruleSchema, _ := autoProps["rule"].(map[string]any)
	ruleProps, _ := ruleSchema["properties"].(map[string]any)
	runOnHostProp, exists := ruleProps["runOnHostId"].(map[string]any)
	if !exists || runOnHostProp["type"] != "string" {
		t.Fatalf("expected save_automation rule.properties.runOnHostId string property, got %+v", ruleProps["runOnHostId"])
	}

	// Verify calling dispatch_tasks forwards targetHostId and repoCanonicalId to RPC action "dispatch".
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var captured map[string]any
	srv := NewServer(dir, st, func(ctx context.Context, action string, raw json.RawMessage) (any, error) {
		if action == "dispatch" {
			_ = json.Unmarshal(raw, &captured)
		}
		return map[string]any{"ok": true}, nil
	})
	_ = srv.HandleMessage(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"dispatch_tasks","arguments":{"taskIds":["t1"],"stationId":"claude","targetHostId":"host-B","repoCanonicalId":"github.com/acme/demo","isCodeTask":true}}}`))
	if captured["targetHostId"] != "host-B" || captured["repoCanonicalId"] != "github.com/acme/demo" {
		t.Fatalf("expected dispatch RPC payload to preserve targetHostId and repoCanonicalId, got %+v", captured)
	}
}
