package probe

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"starhelm/internal/domain"
)

func TestBuildCustomStationProbes(t *testing.T) {
	agents := []domain.CustomAgentConfig{
		{
			ID:           "ds1",
			Name:         "DeepSeek 助手",
			Protocol:     "openai",
			BaseURL:      "https://api.deepseek.com/v1",
			APIKey:       "sk-live",
			Model:        "deepseek-chat",
			ToolsEnabled: true,
			MCPServerIDs: []string{"m1"},
			Enabled:      true,
			ShowInDock:   true,
		},
		{
			ID:           "ollama1",
			Name:         "本地 Ollama",
			Protocol:     "openai",
			BaseURL:      "http://127.0.0.1:11434/v1",
			Model:        "qwen2.5-coder",
			ToolsEnabled: false,
			Enabled:      true,
			ShowInDock:   false,
		},
		{
			ID:      "nokey",
			Name:    "缺 Key 远程模型",
			BaseURL: "https://api.example.com/v1",
			Model:   "demo-model",
			Enabled: true,
		},
	}
	mcps := []domain.MCPServerConfig{{ID: "m1", Name: "fs", Enabled: true}}
	probes := BuildCustomStationProbes(agents, nil, mcps)
	if len(probes) != 3 {
		t.Fatalf("expected 3 custom probes, got %d", len(probes))
	}
	if !probes[0].Ready || !probes[0].ShowInDock || !probes[0].IsCustom || probes[0].ID != "custom:ds1" {
		t.Fatalf("unexpected probe[0]: %+v", probes[0])
	}
	if !probes[1].Ready || probes[1].ShowInDock {
		t.Fatalf("expected local ollama ready without key and hidden in dock, got %+v", probes[1])
	}
	if probes[2].Ready {
		t.Fatalf("expected remote custom agent without key to be not ready, got %+v", probes[2])
	}
}

func TestParseCodexTomlAndJSONMCPFiles(t *testing.T) {
	dir := t.TempDir()
	tomlPath := filepath.Join(dir, "config.toml")
	tomlContent := `
model = "gpt-5.4"

[mcp_servers.context7]
command = "npx"
args = ["-y", "@upstash/context7-mcp"]

[mcp_servers.context7.env]
API_TOKEN = "secret-tok"

[mcp_servers.remote_docs]
url = "https://mcp.example.com/sse"

[mcp_servers.disabled_srv]
command = "node"
enabled = false
`
	if err := os.WriteFile(tomlPath, []byte(tomlContent), 0o644); err != nil {
		t.Fatal(err)
	}
	parsed := parseCodexTomlMCPFile(tomlPath)
	if len(parsed) != 2 {
		t.Fatalf("expected 2 enabled codex MCPs, got %d (%+v)", len(parsed), parsed)
	}
	c7 := parsed["context7"]
	if c7.Command != "npx" || len(c7.Args) != 2 || c7.Env["API_TOKEN"] != "secret-tok" {
		t.Fatalf("unexpected context7 parsed: %+v", c7)
	}
	rd := parsed["remote_docs"]
	if rd.Transport != "http" || rd.URL != "https://mcp.example.com/sse" {
		t.Fatalf("unexpected remote_docs parsed: %+v", rd)
	}

	jsonPath := filepath.Join(dir, "mcp.json")
	jsonContent := `{"mcpServers":{"fs":{"command":"npx","args":["-y","fs-mcp"]},"httpSrv":{"url":"http://127.0.0.1:9999/mcp","headers":{"Authorization":"Bearer x"}}}}`
	if err := os.WriteFile(jsonPath, []byte(jsonContent), 0o644); err != nil {
		t.Fatal(err)
	}
	jParsed := parseJSONMCPFile(jsonPath)
	if len(jParsed) != 2 || jParsed["fs"].Transport != "stdio" || jParsed["httpSrv"].Transport != "http" {
		t.Fatalf("unexpected json MCP parse: %+v", jParsed)
	}
}

func TestProbeAllStationsIncludesAllSevenBuiltIns(t *testing.T) {
	pr := New()
	cfg := domain.DefaultSettings()
	cfg.StationOverrides = map[domain.StationID]domain.StationOverride{
		domain.StationCodex: {StationID: domain.StationCodex, HiddenInDock: true},
	}
	cfg.CustomAgents = []domain.CustomAgentConfig{
		{ID: "c1", Name: "TestLocal", Protocol: "openai", BaseURL: "http://127.0.0.1:11434/v1", Model: "m1", Enabled: true, ShowInDock: true},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*1e9)
	defer cancel()
	stations := pr.ProbeAllStations(ctx, cfg, true)
	seen := map[domain.StationID]domain.StationProbe{}
	for _, s := range stations {
		seen[s.ID] = s
	}
	for _, want := range []domain.StationID{
		domain.StationClaude,
		domain.StationCodex,
		domain.StationCursor,
		domain.StationDeepSeekHarness,
		domain.StationOrca,
		domain.StationAgy,
		domain.StationT3Code,
		domain.StationID("custom:c1"),
	} {
		if _, ok := seen[want]; !ok {
			t.Fatalf("expected station %q in ProbeAllStations output", want)
		}
	}
	if seen[domain.StationCodex].ShowInDock {
		t.Fatalf("expected HiddenInDock=true to set ShowInDock=false on codex")
	}
	if !seen[domain.StationID("custom:c1")].Ready {
		t.Fatalf("expected local custom station to be ready")
	}
}
