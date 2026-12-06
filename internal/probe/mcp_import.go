package probe

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"

	"starhelm/internal/domain"
)

// DiscoverLocalMCPConfigs performs a read-only scan of standard local agent MCP configuration files
// (Claude Code, Cursor, Antigravity/Gemini, Codex) and returns masked previews for UI display
// plus a server-side map keyed by SourceKey for safe one-click server-side import (secrets never touch UI).
func DiscoverLocalMCPConfigs(existing []domain.MCPServerConfig) ([]domain.DiscoveredMCPServer, map[string]domain.MCPServerConfig) {
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return nil, map[string]domain.MCPServerConfig{}
	}

	existingSig := make(map[string]bool, len(existing))
	for _, ex := range existing {
		existingSig[mcpDedupSig(ex.Name, ex.Transport, ex.Command, ex.URL)] = true
		existingSig[strings.ToLower(strings.TrimSpace(ex.Name))] = true
	}

	fullMap := make(map[string]domain.MCPServerConfig)
	var previews []domain.DiscoveredMCPServer
	seenKey := make(map[string]bool)

	addEntry := func(sourceHint, sourceFile, name string, cfg domain.MCPServerConfig) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		cfg.Name = name
		cfg.SourceHint = sourceHint
		cfg.Enabled = true
		if cfg.Transport == "" {
			if strings.TrimSpace(cfg.URL) != "" {
				cfg.Transport = "http"
			} else if strings.TrimSpace(cfg.Command) != "" {
				cfg.Transport = "stdio"
			} else {
				return
			}
		}
		sourceKey := sourceHint + ":" + name
		if seenKey[sourceKey] {
			return
		}
		seenKey[sourceKey] = true
		fullMap[sourceKey] = cfg

		already := existingSig[mcpDedupSig(name, cfg.Transport, cfg.Command, cfg.URL)] || existingSig[strings.ToLower(name)]
		previews = append(previews, domain.DiscoveredMCPServer{
			SourceKey:       sourceKey,
			Name:            name,
			Transport:       cfg.Transport,
			Command:         cfg.Command,
			Args:            append([]string(nil), cfg.Args...),
			URL:             cfg.URL,
			HasEnv:          len(cfg.Env) > 0,
			HasHeaders:      len(cfg.Headers) > 0,
			SourceHint:      sourceHint,
			SourceFile:      sourceFile,
			AlreadyImported: already,
		})
	}

	// 1. JSON mcpServers sources: Claude, Cursor, Antigravity/Gemini
	jsonSources := []struct {
		hint string
		path string
	}{
		{"claude", filepath.Join(home, ".claude.json")},
		{"cursor", filepath.Join(home, ".cursor", "mcp.json")},
		{"agy", filepath.Join(home, ".gemini", "config", "mcp_config.json")},
		{"agy", filepath.Join(home, ".gemini", "antigravity", "mcp_config.json")},
	}
	if runtime.GOOS == "darwin" {
		jsonSources = append(jsonSources, struct {
			hint string
			path string
		}{"claude", filepath.Join(home, "Library", "Application Support", "Claude", "claude_desktop_config.json")})
	} else if runtime.GOOS == "windows" {
		if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
			jsonSources = append(jsonSources, struct {
				hint string
				path string
			}{"claude", filepath.Join(appData, "Claude", "claude_desktop_config.json")})
		}
	}
	for _, src := range jsonSources {
		entries := parseJSONMCPFile(src.path)
		for name, cfg := range entries {
			addEntry(src.hint, src.path, name, cfg)
		}
	}

	// 2. Codex TOML config (~/.codex/config.toml -> [mcp_servers.<name>])
	codexTomlPath := filepath.Join(home, ".codex", "config.toml")
	for name, cfg := range parseCodexTomlMCPFile(codexTomlPath) {
		addEntry("codex", codexTomlPath, name, cfg)
	}

	sort.Slice(previews, func(i, j int) bool {
		if previews[i].SourceHint != previews[j].SourceHint {
			return previews[i].SourceHint < previews[j].SourceHint
		}
		return strings.ToLower(previews[i].Name) < strings.ToLower(previews[j].Name)
	})
	return previews, fullMap
}

func mcpDedupSig(name, transport, command, url string) string {
	return strings.ToLower(strings.TrimSpace(name)) + "|" +
		strings.ToLower(strings.TrimSpace(transport)) + "|" +
		strings.ToLower(strings.TrimSpace(command)) + "|" +
		strings.ToLower(strings.TrimSpace(url))
}

func parseJSONMCPFile(path string) map[string]domain.MCPServerConfig {
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return nil
	}
	var root struct {
		MCPServers map[string]struct {
			Type      string            `json:"type"`
			Transport string            `json:"transport"`
			Command   string            `json:"command"`
			Args      []string          `json:"args"`
			Env       map[string]string `json:"env"`
			URL       string            `json:"url"`
			ServerURL string            `json:"serverUrl"`
			Headers   map[string]string `json:"headers"`
			Disabled  bool              `json:"disabled"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(data, &root); err != nil || len(root.MCPServers) == 0 {
		return nil
	}
	out := make(map[string]domain.MCPServerConfig, len(root.MCPServers))
	for name, raw := range root.MCPServers {
		if raw.Disabled {
			continue
		}
		u := strings.TrimSpace(raw.URL)
		if u == "" {
			u = strings.TrimSpace(raw.ServerURL)
		}
		cmd := strings.TrimSpace(raw.Command)
		if u == "" && cmd == "" {
			continue
		}
		tr := strings.ToLower(strings.TrimSpace(raw.Transport))
		if tr == "" {
			tr = strings.ToLower(strings.TrimSpace(raw.Type))
		}
		if tr == "sse" || tr == "streamable-http" || tr == "streamable_http" || tr == "http" || (u != "" && cmd == "") {
			tr = "http"
		} else {
			tr = "stdio"
		}
		out[name] = domain.MCPServerConfig{
			Name:       name,
			Transport:  tr,
			Command:    cmd,
			Args:       append([]string(nil), raw.Args...),
			Env:        cloneStringMap(raw.Env),
			HasEnv:     len(raw.Env) > 0,
			URL:        u,
			Headers:    cloneStringMap(raw.Headers),
			HasHeaders: len(raw.Headers) > 0,
			Enabled:    true,
		}
	}
	return out
}

var tomlSectionRe = regexp.MustCompile(`^\s*\[([^\]]+)\]\s*$`)

// parseCodexTomlMCPFile extracts [mcp_servers.<name>] tables (and optional .env / .http_headers subtables)
// from ~/.codex/config.toml without external TOML dependencies.
func parseCodexTomlMCPFile(path string) map[string]domain.MCPServerConfig {
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return nil
	}
	out := map[string]domain.MCPServerConfig{}
	var curName, curSub string
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	for _, rawLine := range lines {
		line := strings.TrimSpace(stripTomlInlineComment(rawLine))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if m := tomlSectionRe.FindStringSubmatch(line); len(m) == 2 {
			sec := strings.TrimSpace(m[1])
			curName, curSub = "", ""
			if strings.HasPrefix(sec, "mcp_servers.") {
				rest := strings.TrimPrefix(sec, "mcp_servers.")
				parts := splitTomlSectionPath(rest)
				if len(parts) >= 1 {
					curName = parts[0]
					if len(parts) >= 2 {
						curSub = parts[1]
					}
					if _, ok := out[curName]; !ok {
						out[curName] = domain.MCPServerConfig{Name: curName, Enabled: true}
					}
				}
			}
			continue
		}
		if curName == "" {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.Trim(strings.TrimSpace(line[:eq]), `"'`)
		val := strings.TrimSpace(line[eq+1:])
		cfg := out[curName]
		switch curSub {
		case "env":
			if cfg.Env == nil {
				cfg.Env = map[string]string{}
			}
			cfg.Env[key] = unquoteTomlString(val)
			cfg.HasEnv = true
		case "http_headers", "headers":
			if cfg.Headers == nil {
				cfg.Headers = map[string]string{}
			}
			cfg.Headers[key] = unquoteTomlString(val)
			cfg.HasHeaders = true
		case "":
			switch key {
			case "command":
				cfg.Command = unquoteTomlString(val)
				if cfg.Transport == "" {
					cfg.Transport = "stdio"
				}
			case "args":
				cfg.Args = parseTomlStringArray(val)
			case "url":
				cfg.URL = unquoteTomlString(val)
				cfg.Transport = "http"
			case "enabled":
				if strings.EqualFold(val, "false") {
					cfg.Enabled = false
				}
			}
		}
		out[curName] = cfg
	}
	for name, cfg := range out {
		if !cfg.Enabled || (strings.TrimSpace(cfg.Command) == "" && strings.TrimSpace(cfg.URL) == "") {
			delete(out, name)
		}
	}
	return out
}

func splitTomlSectionPath(s string) []string {
	var parts []string
	var cur strings.Builder
	inQuote := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuote != 0 {
			if c == inQuote {
				inQuote = 0
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
			continue
		}
		if c == '.' {
			parts = append(parts, strings.TrimSpace(cur.String()))
			cur.Reset()
			continue
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		parts = append(parts, strings.TrimSpace(cur.String()))
	}
	return parts
}

func stripTomlInlineComment(line string) string {
	inQuote := byte(0)
	escaped := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if inQuote != 0 {
			if escaped {
				escaped = false
			} else if c == '\\' && inQuote == '"' {
				escaped = true
			} else if c == inQuote {
				inQuote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
		} else if c == '#' {
			return line[:i]
		}
	}
	return line
}

func unquoteTomlString(val string) string {
	val = strings.TrimSpace(val)
	if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
		var s string
		if err := json.Unmarshal([]byte(val), &s); err == nil {
			return s
		}
		return val[1 : len(val)-1]
	}
	if len(val) >= 2 && val[0] == '\'' && val[len(val)-1] == '\'' {
		return val[1 : len(val)-1]
	}
	return val
}

func parseTomlStringArray(val string) []string {
	val = strings.TrimSpace(val)
	if !strings.HasPrefix(val, "[") || !strings.HasSuffix(val, "]") {
		return nil
	}
	var arr []string
	if err := json.Unmarshal([]byte(val), &arr); err == nil {
		return arr
	}
	inner := strings.TrimSpace(val[1 : len(val)-1])
	if inner == "" {
		return nil
	}
	var out []string
	var cur strings.Builder
	inQuote := byte(0)
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if inQuote != 0 {
			if c == inQuote {
				inQuote = 0
			}
			cur.WriteByte(c)
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
			cur.WriteByte(c)
		} else if c == ',' {
			if s := unquoteTomlString(cur.String()); s != "" {
				out = append(out, s)
			}
			cur.Reset()
		} else {
			cur.WriteByte(c)
		}
	}
	if s := unquoteTomlString(cur.String()); s != "" {
		out = append(out, s)
	}
	return out
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	cp := make(map[string]string, len(m))
	for k, v := range m {
		cp[k] = v
	}
	return cp
}
