package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"starhelm/internal/agents"
	"starhelm/internal/domain"
	"starhelm/internal/probe"
	"starhelm/internal/scheduler"
	"starhelm/internal/sources"
	"starhelm/internal/store"
)

func TestCustomAgentAndMCPSecretMaskingAndDockToggle(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer super-secret-ca-key" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"OK"}}]}`)
	}))
	defer mockLLM.Close()

	reg := agents.NewRegistry()
	pr := probe.New()
	sy := sources.NewSyncer(st)
	sched := scheduler.New(st, pr, sy, reg, nil, func(string, any) {})
	svc := NewService(st, sched, nil, nil, true)

	// 1. Save settings containing secrets for CustomAgent, MCPServer, and DeepSeek Harness override
	cfg := domain.DefaultSettings()
	cfg.StationOverrides[domain.StationDeepSeekHarness] = domain.StationOverride{
		StationID:  domain.StationDeepSeekHarness,
		LaunchMode: "acp",
		APIKey:     "dsh-secret-key",
		HasAPIKey:  true,
		Enabled:    true,
	}
	cfg.CustomAgents = []domain.CustomAgentConfig{
		{
			ID:           "ca_1",
			Name:         "My DeepSeek",
			Protocol:     "openai",
			BaseURL:      mockLLM.URL + "/v1",
			APIKey:       "super-secret-ca-key",
			HasAPIKey:    true,
			Model:        "deepseek-chat",
			ToolsEnabled: true,
			Enabled:      true,
			ShowInDock:   true,
		},
	}
	cfg.MCPServers = []domain.MCPServerConfig{
		{
			ID:         "mcp_1",
			Name:       "secret-mcp",
			Transport:  "http",
			URL:        "http://127.0.0.1:9000/mcp",
			Headers:    map[string]string{"Authorization": "Bearer mcp-secret"},
			HasHeaders: true,
			Enabled:    true,
		},
	}

	rawSave, _ := json.Marshal(cfg)
	res, err := svc.Call(ctx, "saveSettings", rawSave)
	if err != nil {
		t.Fatalf("saveSettings failed: %v", err)
	}
	snap := res.(domain.Snapshot)

	// Verify UI snapshot masks ALL plaintext secrets!
	if snap.Settings.StationOverrides[domain.StationDeepSeekHarness].APIKey != "" || !snap.Settings.StationOverrides[domain.StationDeepSeekHarness].HasAPIKey {
		t.Fatalf("expected dsh APIKey masked in snapshot, got %+v", snap.Settings.StationOverrides[domain.StationDeepSeekHarness])
	}
	if snap.Settings.CustomAgents[0].APIKey != "" || !snap.Settings.CustomAgents[0].HasAPIKey {
		t.Fatalf("expected custom agent APIKey masked in snapshot, got %+v", snap.Settings.CustomAgents[0])
	}
	if len(snap.Settings.MCPServers[0].Headers) != 0 || !snap.Settings.MCPServers[0].HasHeaders {
		t.Fatalf("expected MCP headers masked in snapshot, got %+v", snap.Settings.MCPServers[0])
	}

	// 2. Re-saving masked snapshot from UI must preserve real secrets in SQLite!
	reSave, _ := json.Marshal(snap.Settings)
	if _, err := svc.Call(ctx, "saveSettings", reSave); err != nil {
		t.Fatalf("re-save masked settings failed: %v", err)
	}
	persisted, err := st.LoadSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.StationOverrides[domain.StationDeepSeekHarness].APIKey != "dsh-secret-key" {
		t.Fatalf("expected dsh APIKey preserved, got %q", persisted.StationOverrides[domain.StationDeepSeekHarness].APIKey)
	}
	if persisted.CustomAgents[0].APIKey != "super-secret-ca-key" {
		t.Fatalf("expected custom agent APIKey preserved, got %q", persisted.CustomAgents[0].APIKey)
	}
	if persisted.MCPServers[0].Headers["Authorization"] != "Bearer mcp-secret" {
		t.Fatalf("expected MCP header preserved, got %+v", persisted.MCPServers[0].Headers)
	}

	// 3. testCustomAgent RPC with blank apiKey + hasApiKey=true must use persisted secret and succeed!
	testPayload, _ := json.Marshal(snap.Settings.CustomAgents[0])
	testRes, err := svc.Call(ctx, "testCustomAgent", testPayload)
	if err != nil {
		t.Fatalf("testCustomAgent failed: %v", err)
	}
	testMap := testRes.(map[string]any)
	if ok, _ := testMap["ok"].(bool); !ok {
		t.Fatalf("expected testCustomAgent ok=true, got %+v", testMap)
	}

	// 4. toggleStationDock RPC toggles both built-in and custom stations cleanly
	togBuiltIn, _ := json.Marshal(map[string]any{"stationId": "codex", "showInDock": false})
	if _, err := svc.Call(ctx, "toggleStationDock", togBuiltIn); err != nil {
		t.Fatalf("toggleStationDock(codex) failed: %v", err)
	}
	togCustom, _ := json.Marshal(map[string]any{"stationId": "custom:ca_1", "showInDock": false})
	if _, err := svc.Call(ctx, "toggleStationDock", togCustom); err != nil {
		t.Fatalf("toggleStationDock(custom:ca_1) failed: %v", err)
	}
	persisted2, _ := st.LoadSettings(ctx)
	if !persisted2.StationOverrides[domain.StationCodex].HiddenInDock {
		t.Fatal("expected codex HiddenInDock=true")
	}
	if persisted2.CustomAgents[0].ShowInDock {
		t.Fatal("expected custom agent ca_1 ShowInDock=false")
	}
}
