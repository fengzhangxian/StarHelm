package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestMCPAdoptSessionEnrichesCallerEnvAndForwardsRPC(t *testing.T) {
	// Verify adopt_session is declared in ToolDefinitions with expected schema properties.
	var found *ToolDefinition
	for _, d := range ToolDefinitions() {
		if d.Name == "adopt_session" {
			cp := d
			found = &cp
			break
		}
	}
	if found == nil {
		t.Fatal("adopt_session tool definition not found")
	}
	props, _ := found.InputSchema["properties"].(map[string]any)
	for _, key := range []string{"taskId", "title", "repoPath", "engine", "sessionId", "transcriptPath", "orcaPaneKey", "includeExistingChanges"} {
		if _, ok := props[key]; !ok {
			t.Fatalf("adopt_session schema missing property %q", key)
		}
	}

	// Stand up mock running GUI RPC endpoint to verify auto-injected ORCA_PANE_KEY, callerCwd, callerEnvEngine.
	var capturedAction string
	var capturedPayload map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Action  string          `json:"action"`
			Payload json.RawMessage `json:"payload"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		capturedAction = body.Action
		_ = json.Unmarshal(body.Payload, &capturedPayload)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"result": map[string]any{
				"created":    true,
				"attachMode": "orca",
				"message":    "ok",
			},
		})
	}))
	defer ts.Close()

	dataDir := t.TempDir()
	addr := ts.Listener.Addr().String()
	_ = os.WriteFile(filepath.Join(dataDir, "wake.addr"), []byte(addr), 0o600)
	_ = os.WriteFile(filepath.Join(dataDir, "wake.token"), []byte("tok_adopt_test"), 0o600)

	t.Setenv("ORCA_PANE_KEY", "tab_ext:leaf_1")
	t.Setenv("ANTIGRAVITY_CLI", "1")
	t.Setenv("AGY_CONVERSATION_ID", "conv-env-999")

	srv := NewServer(dataDir, nil, nil)
	rawReq := []byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"adopt_session","arguments":{"title":"从外部终端纳管任务"}}}`)
	respObj := srv.HandleMessage(context.Background(), rawReq)
	if respObj == nil {
		t.Fatal("empty MCP response")
	}
	if capturedAction != "adoptExternalSession" {
		t.Fatalf("expected forwarded action adoptExternalSession, got %q", capturedAction)
	}
	if capturedPayload["orcaPaneKey"] != "tab_ext:leaf_1" {
		t.Fatalf("expected auto-injected orcaPaneKey=tab_ext:leaf_1, got %+v", capturedPayload["orcaPaneKey"])
	}
	if capturedPayload["callerEnvEngine"] != "agy" || capturedPayload["callerEnvSessionId"] != "conv-env-999" {
		t.Fatalf("expected auto-injected env engine/session, got %+v", capturedPayload)
	}
	if cwd, _ := capturedPayload["callerCwd"].(string); cwd == "" {
		t.Fatalf("expected non-empty auto-injected callerCwd, got %+v", capturedPayload)
	}
}
