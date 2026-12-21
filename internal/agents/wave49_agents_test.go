package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"starhelm/internal/domain"
)

var wave49ToolNameRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func TestWave49_MCPToolNameDeduplicationBounds(t *testing.T) {
	t.Run("DeduplicateMCPToolNameStrictlyCapsAt64Chars", func(t *testing.T) {
		seen := map[string]bool{}
		base64 := "mcp__" + strings.Repeat("a", 28) + "__" + strings.Repeat("b", 29)
		if len(base64) != 64 {
			t.Fatalf("expected test baseName len=64, got %d", len(base64))
		}

		for i := 0; i < 120; i++ {
			got := deduplicateMCPToolName(base64, func(cand string) bool {
				return seen[cand]
			})
			if seen[got] {
				t.Fatalf("iteration %d produced duplicate tool name %q", i, got)
			}
			if len(got) == 0 || len(got) > 64 {
				t.Fatalf("iteration %d produced invalid length %d: %q", i, len(got), got)
			}
			if !wave49ToolNameRe.MatchString(got) {
				t.Fatalf("iteration %d produced tool name violating ^[a-zA-Z0-9_-]{1,64}$: %q", i, got)
			}
			seen[got] = true
		}

		// Verify multi-digit suffixes (_2, _10, _100) all stayed strictly at 64 chars.
		for _, suffix := range []string{"_2", "_10", "_100"} {
			want := base64[:64-len(suffix)] + suffix
			if !seen[want] {
				t.Fatalf("expected deduplicated name %q (len=%d) to be generated", want, len(want))
			}
		}
	})

	t.Run("ConnectAllDeduplicatesCollidingToolsWithin64Chars", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params map[string]any  `json:"params"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch req.Method {
			case "initialize":
				_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2024-11-05","capabilities":{},"serverInfo":{"name":"mock","version":"1.0"}}}`, string(req.ID))
			case "notifications/initialized":
				w.WriteHeader(http.StatusAccepted)
			case "tools/list":
				// Three colliding tool names that sanitize to the exact same 24-char prefix!
				tools := make([]map[string]any, 0, 12)
				for i := 0; i < 12; i++ {
					tools = append(tools, map[string]any{
						"name":        fmt.Sprintf("very_long_colliding_tool_prefix_%02d", i),
						"description": fmt.Sprintf("tool %d", i),
						"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
					})
				}
				res, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(req.ID),
					"result":  map[string]any{"tools": tools},
				})
				_, _ = w.Write(res)
			case "tools/call":
				name, _ := req.Params["name"].(string)
				res, _ := json.Marshal(map[string]any{
					"jsonrpc": "2.0",
					"id":      json.RawMessage(req.ID),
					"result": map[string]any{
						"content": []map[string]any{{"type": "text", "text": "called:" + name}},
					},
				})
				_, _ = w.Write(res)
			}
		}))
		defer srv.Close()

		mgr := NewMCPManager()
		defer mgr.Close()

		// Two enabled servers whose names also collide after 24-char sanitization -> 24 colliding tools!
		warnings := mgr.ConnectAll(context.Background(), []domain.MCPServerConfig{
			{Name: "very_long_mcp_server_name_alpha_1", Transport: "http", URL: srv.URL, Enabled: true},
			{Name: "very_long_mcp_server_name_alpha_2", Transport: "http", URL: srv.URL, Enabled: true},
		})
		if len(warnings) != 0 {
			t.Fatalf("unexpected ConnectAll warnings: %v", warnings)
		}

		defs := mgr.ToolDefs()
		if len(defs) != 24 {
			t.Fatalf("expected 24 mounted tools, got %d", len(defs))
		}
		seen := make(map[string]bool, len(defs))
		for _, td := range defs {
			if seen[td.Name] {
				t.Fatalf("duplicate mounted tool name %q", td.Name)
			}
			if len(td.Name) == 0 || len(td.Name) > 64 {
				t.Fatalf("mounted tool name length %d out of bounds: %q", len(td.Name), td.Name)
			}
			if !wave49ToolNameRe.MatchString(td.Name) {
				t.Fatalf("mounted tool name %q violates ^[a-zA-Z0-9_-]{1,64}$", td.Name)
			}
			seen[td.Name] = true
		}

		// Verify a deduplicated tool routes cleanly through CallTool.
		out, err := mgr.CallTool(context.Background(), defs[len(defs)-1].Name, map[string]any{})
		if err != nil {
			t.Fatalf("CallTool(%q): %v", defs[len(defs)-1].Name, err)
		}
		if !strings.HasPrefix(out, "called:very_long_colliding_tool_prefix_") {
			t.Fatalf("unexpected CallTool output: %q", out)
		}
	})
}
